package service

import (
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// Task names for the saved Collection reader.  The consumer dispatches on these, so renaming one strands
// any task already queued under the old name.
const (
	// TaskSavedCollectionIndex picks the accounts that are due for a read and queues one task for each (args: hostname)
	TaskSavedCollectionIndex = "SavedCollection-Index"

	// TaskSavedCollectionMember reads one account's outbox for the Users whose saved Collections feature it
	// (args: hostname, actorId, lease)
	TaskSavedCollectionMember = "SavedCollection-Member"
)

// Timing of the saved Collection reader.  The account's own row owns the retry clock (as a Following's
// NextPoll does), so a failed read is never retried by the queue.
const (
	collectionReaderCadence    = 4 * time.Hour    // How long after a good read the account is read again
	collectionReaderLease      = 15 * time.Minute // How long one server holds an account for a read; a crash frees it after this
	collectionReaderBackoff    = 30 * time.Minute // The wait after a first failed read; it doubles with each one after
	collectionReaderBackoffMax = 24 * time.Hour   // The longest a failing account waits between reads
	collectionReaderRetryMin   = time.Minute      // The shortest wait a 429 can ask for, so Retry-After: 0 does not spin
	collectionReaderRetryMax   = 6 * time.Hour    // The longest wait a 429 can ask for, so one answer cannot park an account for days
	collectionReaderMaxAge     = 7 * 24 * time.Hour
	collectionReaderMaxFailure = 16 // Doublings stop here, so the shift below can never overflow
)

// CollectionReaderCycle counts what one run of the Index task did
type CollectionReaderCycle struct {
	Members int // Accounts that a saved Collection features right now
	Due     int // Of those, accounts that were due and free
	Queued  int // Accounts claimed and queued for a read
	Skipped int // Due accounts left for a later cycle by the domain cap or a host's cap
}

// CollectionReader reads the outboxes of the accounts that saved Collections feature, and puts their public
// posts in the newsfeeds of the Users who saved those Collections.  See AGENTS.md for the design.
type CollectionReader struct {
	savedCollectionService *SavedCollection
	userService            *User
	suggestionService      *Suggestion
	followingService       *Following
	queue                  *queue.Queue
	hostname               string

	settings     func() model.SavedCollectionReaderSettings
	loadDocument func(url string) (streams.Document, error)
	now          func() time.Time
	jitter       func(time.Duration) time.Duration
}

// NewCollectionReader returns a fully initialized CollectionReader service
func NewCollectionReader() CollectionReader {
	return CollectionReader{
		now:    time.Now,
		jitter: jitterQuarter,
	}
}

// Refresh updates any stateful data that is cached inside this service.
func (service *CollectionReader) Refresh(factory *Factory) {
	service.savedCollectionService = factory.SavedCollection()
	service.userService = factory.User()
	service.suggestionService = factory.Suggestion()
	service.followingService = factory.Following()
	service.queue = factory.Queue()
	service.hostname = factory.Hostname()

	domainService := factory.Domain()
	activityService := factory.ActivityStream()

	service.settings = func() model.SavedCollectionReaderSettings {
		return domainService.Cached().SavedCollectionReader()
	}

	// RULE: Accounts are read as the application, never as a User.  One read serves every User who saved a
	// Collection, so it must not carry any one of them, and the stack still applies the SSRF guard and the cache.
	service.loadDocument = func(url string) (streams.Document, error) {
		return activityService.AppClient().Load(url)
	}
}

// Close stops any background processes controlled by this service
func (service *CollectionReader) Close() {
	// Nothing to do here.
}

// collection returns the CollectionMember collection for the provided database session
func (service *CollectionReader) collection(session data.Session) data.Collection {
	return session.Collection("CollectionMember")
}

// Enabled returns TRUE when this domain has turned the reader on
func (service *CollectionReader) Enabled() bool {
	return service.settings().Enabled
}

// Index finds the accounts that are due for a read and queues a task for each.  It reads nothing from other
// servers.  One cycle claims at most MaxMembers accounts for the whole domain and MaxPerHost from any one remote
// server, however many Collections and Users want them, and it claims each with one atomic update on the
// account's row, so servers running Index together queue each account once.  A claim that is never finished (the
// task crashed) frees itself when the lease runs out.
func (service *CollectionReader) Index(session data.Session) (CollectionReaderCycle, error) {

	const location = "service.CollectionReader.Index"

	cycle := CollectionReaderCycle{}
	settings := service.settings()

	// With the switch off nothing is read and nothing is written
	if !settings.Enabled {
		return cycle, nil
	}

	now := service.now().Unix()

	members, err := service.savedCollectionService.MemberActors(session)

	if err != nil {
		return cycle, derp.Wrap(err, location, "Listing members of saved Collections")
	}

	actorIDs := make([]string, 0, len(members))

	for _, member := range members {

		if !isReadableActorID(member.ActorID) {
			log.Debug().Str("location", location).Msg("Skipping a member whose id is not a web address")
			continue
		}

		actorIDs = append(actorIDs, member.ActorID)
	}

	cycle.Members = len(actorIDs)

	if err := service.ensureRows(session, actorIDs, now); err != nil {
		return cycle, derp.Wrap(err, location, "Making rows for new members")
	}

	// A domain-wide cap needs only the oldest few, but a host at its cap leaves its rows at the head of the line,
	// so a few more than the cap are read to leave room for accounts on other servers behind them
	limit := int64(settings.MaxMembers) * 4

	due, err := queries.CollectionMemberDue(session.Context(), service.collection(session), actorIDs, now, limit)

	if err != nil {
		return cycle, derp.Wrap(err, location, "Finding due members")
	}

	slices.SortFunc(due, func(a, b model.CollectionMember) int {

		if a.NextFetch != b.NextFetch {
			return int(a.NextFetch - b.NextFetch)
		}

		return strings.Compare(a.ActorID, b.ActorID)
	})

	cycle.Due = len(due)
	perHost := make(map[string]int)

	for _, row := range due {

		if cycle.Queued >= settings.MaxMembers {
			break
		}

		host := actorHost(row.ActorID)

		if perHost[host] >= settings.MaxPerHost {
			continue
		}

		leaseUntil := now + int64(collectionReaderLease/time.Second)
		claimed, err := queries.CollectionMemberClaim(session.Context(), service.collection(session), row.ActorID, now, leaseUntil)

		if err != nil {
			return cycle, derp.Wrap(err, location, "Claiming member")
		}

		// Another server took it between the read and the claim
		if !claimed {
			continue
		}

		perHost[host]++
		cycle.Queued++

		postcommit.Publish(session, service.queue, TaskSavedCollectionMember, mapof.Any{
			"hostname": service.hostname,
			"actorId":  row.ActorID,
			"lease":    leaseUntil,
		}, queue.WithSignature(collectionMemberSignature(service.hostname, row.ActorID)))
	}

	cycle.Skipped = max(cycle.Due-cycle.Queued, 0)

	return cycle, nil
}

// ensureRows makes the row for every account that has none yet, ready to be read at once
func (service *CollectionReader) ensureRows(session data.Session, actorIDs []string, now int64) error {

	known, err := queries.CollectionMemberKnown(session.Context(), service.collection(session), actorIDs)

	if err != nil {
		return derp.Wrap(err, "service.CollectionReader.ensureRows", "Finding existing rows")
	}

	for _, actorID := range actorIDs {

		if known[actorID] {
			continue
		}

		if err := queries.CollectionMemberEnsure(session.Context(), service.collection(session), actorID, now); err != nil {
			return derp.Wrap(err, "service.CollectionReader.ensureRows", "Making row")
		}
	}

	return nil
}

// loadRow loads the row for one account
func (service *CollectionReader) loadRow(session data.Session, actorID string) (model.CollectionMember, bool, error) {

	rows := make([]model.CollectionMember, 0, 1)

	if err := service.collection(session).Query(&rows, exp.Equal("actorId", actorID), option.MaxRows(1)); err != nil {
		return model.CollectionMember{}, false, derp.Wrap(err, "service.CollectionReader.loadRow", "Querying row")
	}

	if len(rows) == 0 {
		return model.CollectionMember{}, false, nil
	}

	return rows[0], true, nil
}

// collectionMemberSignature names the one read task that may wait for an account at a time
func collectionMemberSignature(hostname string, actorID string) string {
	return TaskSavedCollectionMember + ":" + hostname + ":" + actorID
}

// isReadableActorID returns TRUE for an actor id this server may ask for: an absolute web address with a host.
// The client stack's SSRF guard decides which hosts it will actually reach.
func isReadableActorID(actorID string) bool {

	parsed, err := url.Parse(actorID)

	if err != nil {
		return false
	}

	return ((parsed.Scheme == "https") || (parsed.Scheme == "http")) && (parsed.Hostname() != "") && (parsed.User == nil)
}

// actorHost returns the server an actor id lives on, in lowercase, with its port.  It is what the per-host cap counts.
func actorHost(actorID string) string {

	parsed, err := url.Parse(actorID)

	if err != nil {
		return ""
	}

	return strings.ToLower(parsed.Host)
}

// backoffDelay returns how long an account waits after its Nth failed read in a row (1 for the first): the base
// doubles each time and stops at the ceiling.  It does not apply jitter.
func backoffDelay(failures int) time.Duration {

	exponent := min(max(failures-1, 0), collectionReaderMaxFailure)
	delay := collectionReaderBackoff << exponent

	return min(delay, collectionReaderBackoffMax)
}

// jitterQuarter spreads a delay by up to a quarter either way, so accounts that failed together do not retry together
func jitterQuarter(delay time.Duration) time.Duration {
	factor := 0.75 + (rand.Float64() * 0.5) // #nosec G404 -- spreads retries, not a secret
	return time.Duration(float64(delay) * factor)
}
