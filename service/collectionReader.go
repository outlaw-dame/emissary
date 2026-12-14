package service

import (
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"sync"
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
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Task names for the saved Collection reader.  The consumer dispatches on these, so renaming one strands
// any task already queued under the old name.
const (
	// TaskSavedCollectionIndex picks the accounts that are due for a read and queues one task for each (args: hostname)
	TaskSavedCollectionIndex = "SavedCollection-Index"

	// TaskSavedCollectionMember reads one account's outbox for the Users whose saved Collections feature it
	// (args: hostname, actorId)
	TaskSavedCollectionMember = "SavedCollection-Member"

	// TaskSavedCollectionReconcile takes the posts of accounts a Collection no longer carries off the feeds of
	// the Users who saved it (args: hostname, collectionId)
	TaskSavedCollectionReconcile = "SavedCollection-Reconcile"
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

	collectionReaderIndexEvery = 2 * time.Hour      // How often the scheduler queues Index; it paces the rotating reconcile
	collectionReaderIdleGrace  = 7 * 24 * time.Hour // How long an account nobody features keeps its row, so a short gap keeps its stop point
)

// Bounds on the idle row sweep, so one cycle never walks a huge table
const (
	collectionReaderIdlePage  = 500 // Rows read per query
	collectionReaderIdlePages = 10  // Queries per cycle; what is past them waits for a later cycle
)

// CollectionReaderCycle counts what one run of the Index task did
type CollectionReaderCycle struct {
	Members int // Accounts that a saved Collection features right now
	Due     int // Of those, accounts that were due and free, and within their server's cap (the rest wait for a later cycle)
	Queued  int // Accounts claimed and queued for a read
	Skipped int // Due accounts left for a later cycle by the domain cap, or because another server claimed them first

	Reconciled int // Posts taken off feeds because their account is no longer featured
	Idle       int // Rows deleted because no saved Collection has wanted the account for a long while

	Rechecked int // Stored posts looked at again to see they still exist and are public
	Withdrawn int // Of those, posts taken off feeds because they were deleted or made private

	Revived int // Accounts marked gone that answered again (and did not say they withdrew), and are back on the lists that name them
}

// CollectionReader reads the outboxes of the accounts that saved Collections feature, and puts their public
// posts in the newsfeeds of the Users who saved those Collections.  See AGENTS.md for the design.
type CollectionReader struct {
	savedCollectionService *SavedCollection
	userService            *User
	suggestionService      *Suggestion
	followingService       *Following
	remoteProfileService   *RemoteProfile
	queue                  *queue.Queue
	hostname               string

	settings     func() model.SavedCollectionReaderSettings
	allowHTTP    func() bool // TRUE on a local or private-network instance, where members may be reached over plain http
	loadDocument func(url string) (streams.Document, error)
	now          func() time.Time
	jitter       func(time.Duration) time.Duration

	// warnedSwitch remembers which unrecognized switch values were already logged, so the warning comes once per
	// process for each one and not on every cycle
	warnedSwitch sync.Map

	// recheckBudget replaces collectionReaderRecheckBudget when set.  Only tests set it, to prove the cap stops a cycle.
	recheckBudget time.Duration

	// afterAudiences runs between working out who reads an account's posts and saving them.  Only tests set it,
	// to unsave in that gap.
	afterAudiences func()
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
	service.remoteProfileService = factory.RemoteProfile()
	service.queue = factory.Queue()
	service.hostname = factory.Hostname()

	domainService := factory.Domain()
	activityService := factory.ActivityStream()

	service.settings = func() model.SavedCollectionReaderSettings {
		return service.domainSettings(domainService.Cached())
	}

	// RULE: Same rule as the rest of the client stack: plain http is for a local or private-network instance only
	service.allowHTTP = activityService.AllowPrivateIPs

	// RULE: Accounts are read as the application, never as a User.  One read serves every User who saved a
	// Collection, so it must not carry any one of them, and the stack still applies the SSRF guard and the cache.
	service.loadDocument = func(url string) (streams.Document, error) {
		return activityService.AppClient().Load(url)
	}
}

// domainSettings returns the reader's settings for a Domain, and logs one warning (per value, per process) when the
// switch holds a value that is not recognized.  Such a value leaves the reader on, so without the warning an operator
// who typed "disable" would never learn it did nothing.
func (service *CollectionReader) domainSettings(domain *model.Domain) model.SavedCollectionReaderSettings {

	if value := domain.SavedCollectionReaderUnrecognized(); value != "" {

		// The value comes from the database, so keep what is logged, and what is remembered, short
		if len(value) > 64 {
			value = value[:64]
		}

		if _, seen := service.warnedSwitch.LoadOrStore(value, true); !seen {
			log.Warn().
				Str("location", "service.CollectionReader.domainSettings").
				Str("key", model.DomainDataSavedCollectionReader).
				Str("value", value).
				Msg("Saved Collection reader switch is not recognized, so the reader stays ON.  To turn it off use off, false, no, 0 or disabled")
		}
	}

	return domain.SavedCollectionReader()
}

// Close stops any background processes controlled by this service
func (service *CollectionReader) Close() {
	// Nothing to do here.
}

// collection returns the CollectionMember collection for the provided database session
func (service *CollectionReader) collection(session data.Session) data.Collection {
	return session.Collection(collectionMembersCollection)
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
//
// With the switch off, Index queues no read and fetches nothing from other servers, but it still runs the
// rotating reconcile that takes the posts of accounts no longer featured off the feeds that hold them, so an
// operator who turns the reader off does not strand what it stored.  It skips even that when no
// Collection-brought post is stored.
//
// With the switch on, Index is a no-op only when there is no save, no stored post and no CollectionMember row: it
// then reads at most one row from each of three collections (the NewsFeed read goes through a partial index and looks
// at no documents when there is no match), writes nothing, queues nothing and asks no other server for anything
// (see hasWork).  If any of the three exists, the whole cycle runs, and that includes reviving gone accounts, which
// can fetch.
func (service *CollectionReader) Index(session data.Session) (CollectionReaderCycle, error) {

	const location = "service.CollectionReader.Index"

	cycle := CollectionReaderCycle{}
	settings := service.settings()

	now := service.now().Unix()

	// RULE: When there is nothing for this task to do, it must not scan every save and every list to find that out
	busy, err := service.hasWork(session, settings.Enabled)

	if err != nil {
		return cycle, derp.Wrap(err, location, "Looking for work")
	}

	if !busy {
		return cycle, nil
	}

	states, err := service.savedCollectionService.savedStates(session)

	if err != nil {
		return cycle, derp.Wrap(err, location, "Listing members of saved Collections")
	}

	// Self-healing: this is the one place that sees every saved Collection's members as they are now, so it also
	// takes the posts of accounts that dropped out (left the list, withdrew consent, owner went private) off the
	// feeds, in case the change that did it was missed or its task was lost.  Each cycle checks a share of them.
	// RULE: This runs with the switch off too.  An operator who turns the reader off keeps the posts it stored, and
	// a member who withdraws afterwards must still have theirs removed.  It only deletes and reads nothing from
	// other servers, and it is skipped above when no such post exists.
	cycle.Reconciled = int(service.savedCollectionService.reconcileStates(session, states, now/int64(collectionReaderIndexEvery/time.Second)))

	// With the switch off nothing is read, and no row or task is made
	if !settings.Enabled {
		return cycle, nil
	}

	members := membersOf(states)

	actorIDs := make([]string, 0, len(members))

	for _, member := range members {

		if !service.isReadableActorID(member.ActorID) {
			log.Debug().Str("location", location).Msg("Skipping a member whose id is not a web address")
			continue
		}

		actorIDs = append(actorIDs, member.ActorID)
	}

	cycle.Members = len(actorIDs)

	if err := service.ensureRows(session, actorIDs, now); err != nil {
		return cycle, derp.Wrap(err, location, "Making rows for new members")
	}

	// The query applies each server's cap while it walks the due rows oldest first, so a server with a great many
	// due accounts cannot fill the answer and leave the others waiting behind it
	due, err := queries.CollectionMemberDue(session.Context(), service.collection(session), actorIDs, now, int64(settings.MaxMembers), settings.MaxPerHost, actorHost)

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

	for _, row := range due {

		if cycle.Queued >= settings.MaxMembers {
			break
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

		cycle.Queued++

		postcommit.Publish(session, service.queue, TaskSavedCollectionMember, mapof.Any{
			"hostname": service.hostname,
			"actorId":  row.ActorID,
		}, queue.WithSignature(collectionMemberSignature(service.hostname, row.ActorID)))
	}

	cycle.Skipped = max(cycle.Due-cycle.Queued, 0)

	// Housekeeping goes last and never fails the cycle: the reads above are what the Users came for
	idle, err := service.deleteIdleRows(session, actorIDs, now)

	if err != nil {
		derp.Report(derp.Wrap(err, location, "Deleting rows nobody wants"))
	}

	cycle.Idle = idle

	cycle.Rechecked, cycle.Withdrawn = service.recheckPosts(session, now)
	cycle.Revived = service.reviveGone(session, now)

	return cycle, nil
}

// hasWork returns FALSE when a cycle has nothing to do, using at most three reads that stop at one row each.  A save is what
// gives the reader work, so it is asked first, and when one exists the cycle runs without further checks.  Without
// a save, the cycle still has work if either of these is left over from a time when there was one:
//
//   - a post a Collection brought, which the reconcile and the recheck take back if its account is no longer featured
//     or has withdrawn;
//   - a CollectionMember row, which deleteIdleRows removes once it has sat idle past its grace period.
//
// With the switch off only the stored posts count, because the cycle does nothing else then.  Gone accounts are not
// a reason to start a cycle on their own: with no save, nobody would see a revived account, and every look at one is
// a request to another server.  Once a cycle runs for another reason, though, reviveGone runs in it and can fetch.
func (service *CollectionReader) hasWork(session data.Session, enabled bool) (bool, error) {

	ctx := session.Context()

	if enabled {

		saved, err := queries.SavedCollectionAny(ctx, session.Collection("SavedCollection"))

		if err != nil || saved {
			return saved, err
		}
	}

	stored, err := queries.NewsFeedHasCollectionItems(ctx, session.Collection("NewsFeed"))

	if err != nil || stored || !enabled {
		return stored, err
	}

	return queries.CollectionMemberAny(ctx, service.collection(session))
}

// deleteIdleRows deletes the rows of accounts that no saved Collection has featured for the grace period: made
// before it, not read since it, and not held.  A row is bookkeeping only, so a wrongly deleted one costs a
// re-read of a few recent posts, and the check is repeated inside the delete, so a row that was read or claimed
// since is kept.  It looks at a bounded number of rows per cycle.
func (service *CollectionReader) deleteIdleRows(session data.Session, wanted []string, now int64) (int, error) {

	const location = "service.CollectionReader.deleteIdleRows"

	cutoff := now - int64(collectionReaderIdleGrace/time.Second)
	demand := make(map[string]bool, len(wanted))

	for _, actorID := range wanted {
		demand[actorID] = true
	}

	var after primitive.ObjectID
	deleted := 0

	for range collectionReaderIdlePages {

		actorIDs, next, err := queries.CollectionMemberIdle(session.Context(), service.collection(session), cutoff, now, after, collectionReaderIdlePage)

		if err != nil {
			return deleted, derp.Wrap(err, location, "Finding idle rows")
		}

		after = next
		unwanted := make([]string, 0, len(actorIDs))

		for _, actorID := range actorIDs {
			if !demand[actorID] {
				unwanted = append(unwanted, actorID)
			}
		}

		count, err := queries.CollectionMemberDeleteIdle(session.Context(), service.collection(session), unwanted, cutoff, now)
		deleted += int(count)

		if err != nil {
			return deleted, derp.Wrap(err, location, "Deleting idle rows")
		}

		if len(actorIDs) < collectionReaderIdlePage {
			break
		}
	}

	return deleted, nil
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

// collectionReconcileSignature names the one reconcile task that may wait for a Collection at a time.  Several
// changes to one list in a row collapse into one run, which reads the list as it is by then.
func collectionReconcileSignature(hostname string, collectionID string) string {
	return TaskSavedCollectionReconcile + ":" + hostname + ":" + collectionID
}

// collectionMemberSignature names the one read task that may wait for an account at a time
func collectionMemberSignature(hostname string, actorID string) string {
	return TaskSavedCollectionMember + ":" + hostname + ":" + actorID
}

// isReadableActorID returns TRUE for an actor id this server may ask for: an absolute https address with a host and
// no embedded credentials.  Plain http is accepted only where the client stack accepts it, on a local or
// private-network instance (allowHTTP), so the Application actor's signed reads never go out unencrypted in
// production.  The client stack's SSRF guard still decides which hosts it will actually reach.
func (service *CollectionReader) isReadableActorID(actorID string) bool {
	return isReadableActorID(actorID, (service.allowHTTP != nil) && service.allowHTTP())
}

func isReadableActorID(actorID string, allowHTTP bool) bool {

	parsed, err := url.Parse(actorID)

	if err != nil {
		return false
	}

	schemeOK := (parsed.Scheme == "https") || ((parsed.Scheme == "http") && allowHTTP)

	return schemeOK && (parsed.Hostname() != "") && (parsed.User == nil)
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
