package service

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Bounds on the work one request for suggestions may do.  Every query below is capped, so a User who follows
// thousands of accounts costs the same few queries as one who follows ten.
const (
	suggestionMaxLocalFollows      = 500             // Local accounts read from the User's own follows and subscriptions
	suggestionMaxFriends           = 200             // Local accounts whose public follows are read for friends_of_friends
	suggestionMaxFriendFollowings  = 10000           // Following rows read from those accounts
	suggestionMinFriends           = 2               // Followers among the User's friends that make friends_of_friends
	suggestionMaxPublications      = 100             // Publications whose Recommends lists are read
	suggestionMaxPopular           = 200             // FediDB popular accounts read
	suggestionMaxInterestTags      = 20              // The User's followed hashtags read for interest, newest first
	suggestionMaxInterestProfiles  = 200             // Remote accounts read that feature one of those hashtags
	suggestionMaxInterestUsers     = 100             // Local Users read that feature one of those hashtags
	suggestionMaxCollectionOwners  = 500             // Newest public, discoverable publications whose Recommends lists are read server-wide for collection counts
	suggestionMaxCollectionRows    = 2000            // Newest Recommends rows read from those publications
	suggestionCollectionTTL        = 2 * time.Minute // How long the raw collection counts are reused (see suggestionCollectionCounts)
	suggestionMaxQueuedRefreshes   = 10              // Unread remote accounts queued for a profile read per request (see RemoteProfile.QueueUnread)
	suggestionMaxDismissals        = 2000            // Dismissals kept per User; past it, a dismissal is not recorded
	suggestionRefreshSourceName    = "suggestions"
	suggestionRefreshSourceReason  = "friends"
	suggestionDismissalsCollection = "SuggestionDismissal"
)

// Suggestion computes the accounts suggested to a User to follow (Mastodon's follow suggestions), and keeps the
// accounts each User dismissed.  See AGENTS.md ("Follow suggestions name only true reasons ...").
type Suggestion struct {
	domainService         *Domain
	userService           *User
	followingService      *Following
	recommendationService *Recommendation
	remoteProfileService  *RemoteProfile
	ruleService           *Rule
	tagFollowService      *TagFollow
	collectionCounts      suggestionCollectionCounts
	host                  string
}

// suggestionCollectionCounts holds the raw per-account collection counts for suggestionCollectionTTL.  The counts
// are the same for every viewer, and they are at most suggestionMaxCollectionRows entries, so this holds nothing
// about any User and cannot grow past that.  It only saves the queries on this one server: another server holds
// its own copy, so nothing may depend on two copies agreeing, and consent is never read from it.  The lock is held
// while the counts load, so a burst of requests waits for one load instead of each running its own.
type suggestionCollectionCounts struct {
	mutex   sync.Mutex
	counts  map[string]int
	expires time.Time
}

// get returns the cached counts while they are fresh, and otherwise loads them.  A failed load is not kept, so
// the next request tries again.  The returned map is shared and must not be changed.
func (cache *suggestionCollectionCounts) get(now time.Time, load func() (map[string]int, error)) (map[string]int, error) {

	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	if (cache.counts != nil) && now.Before(cache.expires) {
		return cache.counts, nil
	}

	counts, err := load()

	if err != nil {
		return nil, err
	}

	cache.counts = counts
	cache.expires = now.Add(suggestionCollectionTTL)
	return counts, nil
}

// clear forgets the counts, so the next request reads them again
func (cache *suggestionCollectionCounts) clear() {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	cache.counts = nil
}

// NewSuggestion returns a fully initialized Suggestion service
func NewSuggestion() Suggestion {
	return Suggestion{}
}

// Refresh updates any stateful data that is cached inside this service.
func (service *Suggestion) Refresh(factory *Factory) {
	service.domainService = factory.Domain()
	service.userService = factory.User()
	service.followingService = factory.Following()
	service.recommendationService = factory.Recommendation()
	service.remoteProfileService = factory.RemoteProfile()
	service.ruleService = factory.Rule()
	service.tagFollowService = factory.TagFollow()
	service.collectionCounts.clear()
	service.host = factory.Host()
}

// Close stops any background processes controlled by this service
func (service *Suggestion) Close() {
	// Nothing to do here.
}

// dismissals returns the SuggestionDismissal collection for the provided database session
func (service *Suggestion) dismissals(session data.Session) data.Collection {
	return session.Collection(suggestionDismissalsCollection)
}

/******************************************
 * Dismissals
 ******************************************/

// Dismiss records that a User never wants an account suggested again.  It is one atomic upsert, so dismissing
// the same account twice, or from two servers at once, leaves one row.  A User holds at most
// suggestionMaxDismissals rows, so one client cannot grow the collection without bound.
func (service *Suggestion) Dismiss(session data.Session, userID primitive.ObjectID, actorID string) error {

	const location = "service.Suggestion.Dismiss"

	actorID = strings.TrimSpace(actorID)

	if userID.IsZero() || (actorID == "") {
		return nil
	}

	// RULE: Each User keeps at most suggestionMaxDismissals.  The count and the write are two steps, so servers
	// racing at the limit can pass it by one write each; the unique index still keeps every row distinct.
	count, err := service.dismissals(session).Count(exp.Equal("userId", userID))

	if err != nil {
		return derp.Wrap(err, location, "Counting dismissals", userID)
	}

	if count >= suggestionMaxDismissals {
		return nil
	}

	if _, err := queries.UpsertSuggestionDismissal(session.Context(), service.dismissals(session), userID, actorID, time.Now().UnixMilli()); err != nil {
		return derp.Wrap(err, location, "Recording dismissal", userID)
	}

	return nil
}

// dismissedActors returns which of the provided accounts the User dismissed
func (service *Suggestion) dismissedActors(session data.Session, userID primitive.ObjectID, actorIDs []string) (map[string]bool, error) {

	result := make(map[string]bool)

	if len(actorIDs) == 0 {
		return result, nil
	}

	rows := make([]model.SuggestionDismissal, 0)
	criteria := exp.Equal("userId", userID).AndIn("actorId", actorIDs)

	if err := service.dismissals(session).Query(&rows, criteria, option.Fields(model.SuggestionDismissalFields()...)); err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.dismissedActors", "Querying dismissals", userID)
	}

	for _, row := range rows {
		result[row.ActorID] = true
	}

	return result, nil
}

// DeleteByUserID removes every dismissal a deleted User recorded
func (service *Suggestion) DeleteByUserID(session data.Session, userID primitive.ObjectID) error {

	if err := service.dismissals(session).HardDelete(exp.Equal("userId", userID)); err != nil {
		return derp.Wrap(err, "service.Suggestion.DeleteByUserID", "Deleting dismissals", userID)
	}

	return nil
}

/******************************************
 * Computing Suggestions
 ******************************************/

// SuggestionList is the result of Query: the candidates, best first, and the records needed to describe them
type SuggestionList struct {
	Candidates   []model.SuggestionCandidate       // Every suggestion, best first
	Users        map[primitive.ObjectID]model.User // The local Users among the candidates
	Publications map[primitive.ObjectID]model.User // The publications named in the candidates' RecommendedBy
	Profiles     map[string]model.RemoteProfile    // The stored profiles of remote candidates, when read
}

// Query returns the accounts to suggest to a User, best first, at most maxResults of them.  Every reason on a
// candidate is true today, and every account the User follows, has asked to follow, blocks, mutes (or whose
// domain they or the server block), or dismissed is left out, as is every account that refused to be
// recommended.  With includeInterests, accounts that feature hashtags the User follows are suggested too, and
// every candidate names the ones it matches (Interests); without it, no interest is read, and the list is
// exactly what it would be if that source did not exist.  The reader's languages (languages) rank the
// candidates, after topic and before activity, friends, and popularity, and remove any only when Strict.
func (service *Suggestion) Query(session data.Session, user *model.User, maxResults int, now time.Time, includeInterests bool, languages model.LanguageFilter) (SuggestionList, error) {

	const location = "service.Suggestion.Query"

	result := SuggestionList{
		Candidates:   make([]model.SuggestionCandidate, 0),
		Users:        make(map[primitive.ObjectID]model.User),
		Publications: make(map[primitive.ObjectID]model.User),
		Profiles:     make(map[string]model.RemoteProfile),
	}

	merger := newSuggestionMerger()

	// Everyone the User follows or asked to follow, and the local accounts among them
	followed, localFollowed, err := service.followedActors(session, user.UserID)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading follows", user.UserID)
	}

	// The local accounts the User follows or subscribes to
	subscribed, err := service.followingService.subscribedActorURLs(session, user)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading subscriptions", user.UserID)
	}

	friends, err := service.localAccounts(session, user, append(localFollowed, subscribed...))

	if err != nil {
		return result, derp.Wrap(err, location, "Loading followed local accounts", user.UserID)
	}

	// 1. featured: the Recommends list of the User who represents this domain
	if err := service.addFeatured(session, user, merger); err != nil {
		return result, derp.Wrap(err, location, "Reading the domain's Recommends list", user.UserID)
	}

	// 2. Recommended by publications the User follows or subscribes to (Emissary's extension only)
	publications := suggestionPublications(friends, user.UserID)

	if err := service.addRecommendedBy(session, publications, merger); err != nil {
		return result, derp.Wrap(err, location, "Reading publications' Recommends lists", user.UserID)
	}

	// The publications are shown as accounts, so load them whole (localAccounts reads only a few fields)
	if len(publications) > 0 {

		publicationIDs := make([]primitive.ObjectID, 0, len(publications))

		for _, publication := range publications {
			publicationIDs = append(publicationIDs, publication.UserID)
		}

		loaded, err := service.userService.Query(session, exp.In("_id", publicationIDs))

		if err != nil {
			return result, derp.Wrap(err, location, "Loading publications", user.UserID)
		}

		for _, publication := range loaded {
			result.Publications[publication.UserID] = publication
		}
	}

	// 3. friends_of_friends: followed by at least two local accounts the User follows, who show their follows
	if err := service.addFriendsOfFriends(session, user.UserID, localFollowed, friends, merger); err != nil {
		return result, derp.Wrap(err, location, "Reading friends' follows", user.UserID)
	}

	// 4. most_followed: FediDB's popular accounts that are recommendable today
	popular, err := service.remoteProfileService.QueryPopular(session, now, suggestionMaxPopular)

	if err != nil {
		return result, derp.Wrap(err, location, "Querying popular accounts")
	}

	for _, profile := range popular {
		candidate := merger.get(profile.ActorID)
		candidate.AddSource(model.SuggestionSourceMostFollowed)
		candidate.PopularRank = remoteProfilePopularRank(profile)
		result.Profiles[profile.ActorID] = profile
	}

	// 5. Interests: accounts that feature hashtags the User follows (Emissary's extension only, and only on request)
	if includeInterests {
		if err := service.addInterests(session, user, merger, &result, now); err != nil {
			return result, derp.Wrap(err, location, "Reading interests", user.UserID)
		}
	}

	// 6. Collections: how many publications on this server list each account (Emissary's extension only, and only on request)
	if includeInterests {
		if err := service.addCollections(session, now, merger); err != nil {
			return result, derp.Wrap(err, location, "Reading collections", user.UserID)
		}
	}

	candidates, err := service.removeExcluded(session, user, merger.list(), followed, &result, now)

	if err != nil {
		return result, derp.Wrap(err, location, "Removing excluded accounts", user.UserID)
	}

	// 7. Pins, directory listings, and opt-ins, read from the profiles already loaded to check consent
	if includeInterests {
		applyProfileSignals(candidates, &result, now)
	}

	// The reader's languages rank what is left, and narrow it only when the client asked them to
	candidates = applyCandidateLanguages(candidates, &result, languages)

	slices.SortStableFunc(candidates, model.CompareSuggestionCandidates)

	if (maxResults > 0) && (len(candidates) > maxResults) {
		candidates = candidates[:maxResults]
	}

	result.Candidates = candidates
	return result, nil
}

// removeExcluded removes every candidate that may not be suggested to this User: the User themself, every
// account they follow or asked to follow (`followed`, from followedActors), what they dismissed, what their
// rules (or the server's) block or mute, accounts that refuse to be recommended, and local accounts that block
// the User.  Follow suggestions and starter packs both use it, so the two never disagree about who may be shown.
func (service *Suggestion) removeExcluded(session data.Session, user *model.User, candidates []model.SuggestionCandidate, followed map[string]bool, result *SuggestionList, now time.Time) ([]model.SuggestionCandidate, error) {

	const location = "service.Suggestion.removeExcluded"

	// Remove everyone the User follows, and the User themself
	candidates = slices.DeleteFunc(candidates, func(candidate model.SuggestionCandidate) bool {
		return followed[candidate.ActorID] || (candidate.ActorID == user.ActivityPubURL())
	})

	// Remove what the User dismissed, and what their rules (or the server's) block or mute
	candidates, err := service.removeDismissedAndFiltered(session, user.UserID, candidates, now)

	if err != nil {
		return nil, derp.Wrap(err, location, "Applying dismissals and rules", user.UserID)
	}

	// Remove accounts that refuse to be recommended
	if candidates, err = service.removeRefusing(session, user.UserID, candidates, result, now); err != nil {
		return nil, derp.Wrap(err, location, "Checking consent", user.UserID)
	}

	// Remove local accounts that block the User
	if candidates, err = service.removeBlockingViewer(session, user, candidates, now); err != nil {
		return nil, derp.Wrap(err, location, "Checking candidates' blocks", user.UserID)
	}

	return candidates, nil
}

// followedActors returns every account the User follows or has asked to follow (any Following, whatever its
// status), by both its actor id and its human-facing URL, and the actor ids of those on this server.  Every
// row is read, because a follow left out of this set would be suggested again; only the local list is capped.
func (service *Suggestion) followedActors(session data.Session, userID primitive.ObjectID) (map[string]bool, []string, error) {

	followed := make(map[string]bool)
	local := make([]string, 0)

	rows, err := service.followingService.Range(session, exp.Equal("userId", userID), option.Fields("_id", "profileUrl", "url"))

	if err != nil {
		return nil, nil, derp.Wrap(err, "service.Suggestion.followedActors", "Querying follows", userID)
	}

	for row := range rows {

		for _, value := range []string{row.ProfileURL, row.URL} {
			if value != "" {
				followed[value] = true
			}
		}

		if actorID := followingActorID(row); service.isLocal(actorID) && (len(local) < suggestionMaxLocalFollows) {
			local = append(local, actorID)
		}
	}

	return followed, local, nil
}

// localAccounts loads the public local Users named by these actor ids, other than the User themself
func (service *Suggestion) localAccounts(session data.Session, user *model.User, actorIDs []string) ([]model.User, error) {

	actorIDs = uniqueStrings(actorIDs)

	if len(actorIDs) == 0 {
		return make([]model.User, 0), nil
	}

	users, err := service.userService.Query(session,
		exp.In("profileUrl", actorIDs).AndEqual("isPublic", true).AndNotEqual("_id", user.UserID),
		option.Fields("_id", "profileUrl", "displayName", "username", "accountType", "isPublic"),
		option.SortAsc("_id"),
		option.MaxRows(suggestionMaxLocalFollows),
	)

	if err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.localAccounts", "Querying local Users")
	}

	return users, nil
}

// addFeatured adds the visible rows of the domain's primary user's Recommends list, as `featured`: the
// accounts the site itself recommends, which is what Mastodon's staff picks are
func (service *Suggestion) addFeatured(session data.Session, user *model.User, merger *suggestionMerger) error {

	if service.domainService == nil {
		return nil
	}

	primaryUserID := service.domainService.Cached().PrimaryUserID

	if primaryUserID.IsZero() {
		return nil
	}

	// RULE: Only a User who still represents the domain speaks for it
	primaryUser := model.NewUser()

	if err := service.userService.LoadByID(session, primaryUserID, &primaryUser); err != nil {

		if derp.IsNotFound(err) {
			return nil
		}

		return derp.Wrap(err, "service.Suggestion.addFeatured", "Loading primary user", primaryUserID)
	}

	if !primaryUser.RepresentsDomain() {
		return nil
	}

	items, err := service.recommendationService.QueryVisible(session, primaryUser.UserID, false)

	if err != nil {
		return derp.Wrap(err, "service.Suggestion.addFeatured", "Reading Recommends list", primaryUserID)
	}

	for _, item := range items {
		merger.get(item.ActorID).AddSource(model.SuggestionSourceFeatured)
	}

	return nil
}

// addRecommendedBy adds the visible rows of every publication's Recommends list, naming the publication.  The
// rows of all the lists are read in one query, and their consent in one more.
func (service *Suggestion) addRecommendedBy(session data.Session, publications []model.User, merger *suggestionMerger) error {

	const location = "service.Suggestion.addRecommendedBy"

	if len(publications) == 0 {
		return nil
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(publications))

	for _, publication := range publications {
		ownerIDs = append(ownerIDs, publication.UserID)
	}

	rows, err := service.recommendationService.Query(session,
		exp.In("userId", ownerIDs).AndEqual("removedDate", 0),
		option.Fields("_id", "userId", "actorId", "rank", "removedDate"),
	)

	if err != nil {
		return derp.Wrap(err, location, "Querying Recommendations")
	}

	actors, err := service.recommendationService.recommendedActors(session, rows)

	if err != nil {
		return derp.Wrap(err, location, "Checking recommended accounts")
	}

	visible := visibleRecommendations(rows, actors, false)

	// Each publication's list, in the order the publications are named, and in each owner's own order
	byOwner := make(map[primitive.ObjectID][]model.Recommendation)

	for _, item := range visible {
		byOwner[item.UserID] = append(byOwner[item.UserID], item.Recommendation)
	}

	for _, publication := range publications {

		list := byOwner[publication.UserID]
		sortRecommendations(list)

		for _, row := range list {
			merger.get(row.ActorID).AddRecommendedBy(publication.UserID)
		}
	}

	return nil
}

// addCollections counts, for each account, the people with a public, discoverable publication on this server
// whose visible Recommends list includes it, wherever the User stands with those publications.  A count is a
// signal and a reason once it reaches model.SuggestionMinCollections; below that it only ranks an account that
// is already a candidate, so a User who follows nothing is not handed everything a single publication
// recommended.  removeExcluded still applies to what this adds.
//
// The raw counts do not depend on who is asking, so they are read once per suggestionCollectionTTL and shared
// (see collectionCounts).  Consent is not cached: the accounts this request would use are checked against the
// database every time, by the same visibility rules as every list, so a refusal takes effect at once.
func (service *Suggestion) addCollections(session data.Session, now time.Time, merger *suggestionMerger) error {

	const location = "service.Suggestion.addCollections"

	counts, err := service.collectionCounts.get(now, func() (map[string]int, error) {
		return service.loadCollectionCounts(session, suggestionMaxCollectionOwners, suggestionMaxCollectionRows)
	})

	if err != nil {
		return derp.Wrap(err, location, "Counting collections")
	}

	// Only the accounts this request could use: already a candidate, or listed often enough to be one
	rows := make([]model.Recommendation, 0, len(counts))

	for actorID, count := range counts {
		if _, exists := merger.byActor[actorID]; exists || (count >= model.SuggestionMinCollections) {
			rows = append(rows, model.Recommendation{ActorID: actorID})
		}
	}

	if len(rows) == 0 {
		return nil
	}

	actors, err := service.recommendationService.recommendedActors(session, rows)

	if err != nil {
		return derp.Wrap(err, location, "Checking recommended accounts")
	}

	// Most-listed first, then by actor id, so the order found never depends on a map's order
	actorIDs := make([]string, 0, len(rows))

	for _, item := range visibleRecommendations(rows, actors, false) {
		actorIDs = append(actorIDs, item.ActorID)
	}

	slices.SortFunc(actorIDs, func(a string, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})

	for _, actorID := range actorIDs {
		merger.get(actorID).FeaturedInCount = counts[actorID]
	}

	return nil
}

// loadCollectionCounts reads the raw collection counts: for each account, how many different people own a
// public, discoverable publication whose list holds it.  Both reads take the newest first, so a list started
// today is counted even on a server with more lists than the caps allow, and each logs when it stops at its
// cap.  Nothing here depends on the viewer, and nothing here checks the listed accounts' consent.
func (service *Suggestion) loadCollectionCounts(session data.Session, maxOwners int, maxRows int) (map[string]int, error) {

	const location = "service.Suggestion.loadCollectionCounts"

	owners, err := service.userService.Query(session,
		exp.In("accountType", model.PublicationAccountTypes()).
			AndEqual("isPublic", true).
			AndEqual("isDiscoverable", true),
		option.Fields("_id", "emailAddress"),
		option.SortDesc("_id"),
		option.MaxRows(int64(maxOwners)),
	)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying publications")
	}

	if len(owners) == 0 {
		return make(map[string]int), nil
	}

	if len(owners) >= maxOwners {
		log.Warn().Int("limit", maxOwners).Msg("Follow suggestions read only the newest publications when counting collections")
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(owners))
	people := make(map[primitive.ObjectID]string, len(owners))

	for _, owner := range owners {
		ownerIDs = append(ownerIDs, owner.UserID)
		people[owner.UserID] = suggestionPersonKey(&owner)
	}

	rows, err := service.recommendationService.Query(session,
		exp.In("userId", ownerIDs).AndEqual("removedDate", 0),
		option.Fields("_id", "userId", "actorId"),
		option.SortDesc("_id"),
		option.MaxRows(int64(maxRows)),
	)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying Recommendations")
	}

	if len(rows) >= maxRows {
		log.Warn().Int("limit", maxRows).Msg("Follow suggestions read only the newest recommendations when counting collections")
	}

	return countCollections(rows, people), nil
}

// suggestionPersonKey names the person behind a publication, so that one person who runs several publications
// is counted once.  The account's email address is the only link between accounts that the database holds; an
// account without one stands for itself.  The key is compared in memory and never stored or logged.
func suggestionPersonKey(owner *model.User) string {

	if email := strings.ToLower(strings.TrimSpace(owner.EmailAddress)); email != "" {
		return "email:" + email
	}

	return "id:" + owner.UserID.Hex()
}

// countCollections counts, for each account, how many different people's lists include it.  `people` names the
// person behind each list's owner (see suggestionPersonKey); an owner it does not name counts as themself.
func countCollections(rows []model.Recommendation, people map[primitive.ObjectID]string) map[string]int {

	seen := make(map[string]map[string]bool)

	for _, row := range rows {

		if (row.ActorID == "") || row.UserID.IsZero() {
			continue
		}

		person, exists := people[row.UserID]

		if !exists {
			person = "id:" + row.UserID.Hex()
		}

		if seen[row.ActorID] == nil {
			seen[row.ActorID] = make(map[string]bool)
		}

		seen[row.ActorID][person] = true
	}

	result := make(map[string]int, len(seen))

	for actorID, persons := range seen {
		result[actorID] = len(persons)
	}

	return result
}

// applyProfileSignals records, on candidates that already passed every consent check, the signals read from
// what was loaded to check them (a local User, or a remote account's RemoteProfile), so it costs no query.  An
// account counts as opted in only when it published both discoverable and indexable as TRUE; one that
// published neither is not held to a refusal, but is not counted as having chosen either.
func applyProfileSignals(candidates []model.SuggestionCandidate, result *SuggestionList, now time.Time) {

	for index := range candidates {

		candidate := &candidates[index]

		if candidate.IsLocal() {

			if user, exists := result.Users[candidate.LocalUserID]; exists {
				candidate.OptedIn = user.IsDiscoverable && user.IsIndexable
			}

			continue
		}

		if profile, exists := result.Profiles[candidate.ActorID]; exists {
			candidate.PinnedCount = remoteProfilePinnedCount(profile)
			candidate.DirectoryCount = remoteProfileDirectoryCount(profile, now)
			candidate.OptedIn = isPublishedTrue(profile.Discoverable) && isPublishedTrue(profile.Indexable)
		}
	}
}

// isPublishedTrue returns TRUE only for a flag its owner published as TRUE
func isPublishedTrue(flag *bool) bool {
	return (flag != nil) && *flag
}

// addFriendsOfFriends adds the accounts that at least suggestionMinFriends of the User's local friends follow,
// counting only follows each friend chose to show on their profile (Following.IsPublic), because a private
// follow must never be revealed by a suggestion
func (service *Suggestion) addFriendsOfFriends(session data.Session, userID primitive.ObjectID, localFollowed []string, friends []model.User, merger *suggestionMerger) error {

	// Only the accounts the User follows count as friends (a subscription alone is not a follow)
	followedSet := make(map[string]bool, len(localFollowed))

	for _, actorID := range localFollowed {
		followedSet[actorID] = true
	}

	friendIDs := make([]primitive.ObjectID, 0, len(friends))

	for _, friend := range friends {
		if followedSet[friend.ProfileURL] && (len(friendIDs) < suggestionMaxFriends) {
			friendIDs = append(friendIDs, friend.UserID)
		}
	}

	if len(friendIDs) < suggestionMinFriends {
		return nil
	}

	rows, err := service.followingService.Query(session,
		exp.In("userId", friendIDs).AndEqual("isPublic", true),
		option.Fields("_id", "userId", "profileUrl", "url"),
		option.SortAsc("_id"),
		option.MaxRows(suggestionMaxFriendFollowings),
	)

	if err != nil {
		return derp.Wrap(err, "service.Suggestion.addFriendsOfFriends", "Querying friends' follows", userID)
	}

	// Add them most-followed first, then by actor id, so the order found never depends on a map's order
	counts := countFriendFollows(rows)
	actorIDs := make([]string, 0, len(counts))

	for actorID, count := range counts {
		if count >= suggestionMinFriends {
			actorIDs = append(actorIDs, actorID)
		}
	}

	slices.SortFunc(actorIDs, func(a string, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})

	for _, actorID := range actorIDs {
		candidate := merger.get(actorID)
		candidate.AddSource(model.SuggestionSourceFriendsOfFriends)
		candidate.FriendCount = counts[actorID]
	}

	return nil
}

// addInterests adds the accounts that feature at least one of the hashtags the User follows (the newest
// suggestionMaxInterestTags of them), naming on each candidate which of the User's tags it matched.  Remote
// accounts come from stored profiles that are recommendable today (RemoteProfile.QueryRecommendableByTags), so
// an interest is never a reason to suggest an account never read; local Users must be public and discoverable
// here, and pass removeRefusing's checks like every other local candidate.  Both reads are bounded.  Matching is
// by NormalizeHashtag on both sides, so a tag's spelling (case, accents, "#") never decides it.
func (service *Suggestion) addInterests(session data.Session, user *model.User, merger *suggestionMerger, result *SuggestionList, now time.Time) error {

	const location = "service.Suggestion.addInterests"

	if service.tagFollowService == nil {
		return nil
	}

	follows, err := service.tagFollowService.QueryByUser(session, user.UserID, exp.All(), option.MaxRows(suggestionMaxInterestTags))

	if err != nil {
		return derp.Wrap(err, location, "Loading followed hashtags", user.UserID)
	}

	interests := newSuggestionInterests(follows)

	if interests.isEmpty() {
		return nil
	}

	spellings := interests.spellings()

	// Local Users whose profile hashtags match, compared without regard to case (idx_User_Hashtags)
	users, err := service.userService.Query(session,
		exp.In("hashtags", spellings).
			AndEqual("isPublic", true).
			AndEqual("isDiscoverable", true).
			AndNotEqual("noRecommend", true).
			AndNotEqual("_id", user.UserID),
		option.Fields("_id", "profileUrl", "hashtags"),
		option.CaseSensitive(false),
		option.SortAsc("_id"),
		option.MaxRows(suggestionMaxInterestUsers),
	)

	if err != nil {
		return derp.Wrap(err, location, "Querying local Users by hashtag")
	}

	// Remote accounts, most recently active first
	profiles, err := service.remoteProfileService.QueryRecommendableByTags(session, spellings, now, suggestionMaxInterestProfiles)

	if err != nil {
		return derp.Wrap(err, location, "Querying RemoteProfiles by featured hashtag")
	}

	for _, localUser := range users {

		if localUser.ProfileURL == "" {
			continue
		}

		full, related := interests.matchWeighted(localUser.FeaturedTags())

		if (len(full) == 0) && (len(related) == 0) {
			continue
		}

		candidate := merger.get(localUser.ProfileURL)

		for _, name := range full {
			candidate.AddInterest(name)
		}

		for _, name := range related {
			candidate.AddRelatedInterest(name)
		}
	}

	for _, profile := range profiles {

		full, related := interests.matchWeighted(profile.FeaturedTags)

		if ((len(full) == 0) && (len(related) == 0)) || (profile.ActorID == "") {
			continue
		}

		candidate := merger.get(profile.ActorID)
		candidate.ActiveUntil = profile.ActiveUntil

		for _, name := range full {
			candidate.AddInterest(name)
		}

		for _, name := range related {
			candidate.AddRelatedInterest(name)
		}

		if _, exists := result.Profiles[profile.ActorID]; !exists {
			result.Profiles[profile.ActorID] = profile
		}
	}

	return nil
}

// removeDismissedAndFiltered removes the accounts the User dismissed, and those an ACTOR or DOMAIN rule of the
// User (or of the whole server) blocks or mutes
func (service *Suggestion) removeDismissedAndFiltered(session data.Session, userID primitive.ObjectID, candidates []model.SuggestionCandidate, now time.Time) ([]model.SuggestionCandidate, error) {

	if len(candidates) == 0 {
		return candidates, nil
	}

	actorIDs := make([]string, 0, len(candidates))

	for _, candidate := range candidates {
		actorIDs = append(actorIDs, candidate.ActorID)
	}

	dismissed, err := service.dismissedActors(session, userID, actorIDs)

	if err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.removeDismissedAndFiltered", "Loading dismissals")
	}

	filtered, err := service.filteredActors(session, userID, actorIDs, now)

	if err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.removeDismissedAndFiltered", "Loading rules")
	}

	return slices.DeleteFunc(candidates, func(candidate model.SuggestionCandidate) bool {
		return dismissed[candidate.ActorID] || filtered[candidate.ActorID]
	}), nil
}

// filteredActors returns which of the provided accounts an ACTOR or DOMAIN rule of the User (or of the whole
// server) blocks or mutes today, reading every rule in one query
func (service *Suggestion) filteredActors(session data.Session, userID primitive.ObjectID, actorIDs []string, now time.Time) (map[string]bool, error) {

	result := make(map[string]bool)

	if len(actorIDs) == 0 {
		return result, nil
	}

	keysByActor := make(map[string][]string, len(actorIDs))
	allKeys := make([]string, 0, len(actorIDs)*3)

	for _, actorID := range actorIDs {
		keys := model.ActorMatchKeys(actorID)
		keysByActor[actorID] = keys
		allKeys = append(allKeys, keys...)
	}

	rules, err := service.ruleService.QueryByMatchKeys(session, userID, uniqueStrings(allKeys))

	if err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.filteredActors", "Loading rules", userID)
	}

	for actorID, keys := range keysByActor {
		if model.NewRuleDispositionForKeys(keys, rules, now.Unix()).IsFiltered() {
			result[actorID] = true
		}
	}

	return result, nil
}

// removeBlockingViewer removes the local candidates who block the User: an unexpired BLOCK rule that the
// candidate owns and that names the User's actor (or this server's domain).  Following an account that blocks
// you is refused anyway, so suggesting one only wastes the User's time and tells them nothing they may know.
// All candidates' rules are read in one query.  A remote account's blocks are never visible here, so only
// local candidates are checked; call it after removeRefusing, which marks them.
func (service *Suggestion) removeBlockingViewer(session data.Session, user *model.User, candidates []model.SuggestionCandidate, now time.Time) ([]model.SuggestionCandidate, error) {

	ownerIDs := make([]primitive.ObjectID, 0)

	for _, candidate := range candidates {
		if candidate.IsLocal() {
			ownerIDs = append(ownerIDs, candidate.LocalUserID)
		}
	}

	keys := model.ActorMatchKeys(user.ActivityPubURL())

	if (len(ownerIDs) == 0) || (len(keys) == 0) {
		return candidates, nil
	}

	criteria := exp.In("userId", ownerIDs).AndIn("matchKey", keys).AndEqual("action", model.RuleActionBlock)
	rules, err := service.ruleService.QuerySummary(session, criteria)

	if err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.removeBlockingViewer", "Querying candidates' rules", user.UserID)
	}

	blocking := blockingOwners(rules, keys, now)

	return slices.DeleteFunc(candidates, func(candidate model.SuggestionCandidate) bool {
		return candidate.IsLocal() && blocking[candidate.LocalUserID]
	}), nil
}

// OwnersBlocking answers, for a group of Users, which of the given local owners have an unexpired BLOCK rule that
// names each one (or their domain): the same rule removeBlockingViewer applies to one viewer, read for all of them
// with one query.  The result is keyed by viewer, then owner, and holds only the pairs that block.  Callers keep
// `viewers` to a few hundred, because the query names every viewer's match keys.
func (service *Suggestion) OwnersBlocking(session data.Session, viewers []model.User, ownerIDs []primitive.ObjectID, now time.Time) (map[primitive.ObjectID]map[primitive.ObjectID]bool, error) {

	result := make(map[primitive.ObjectID]map[primitive.ObjectID]bool)
	keysOf := make(map[primitive.ObjectID][]string, len(viewers))
	allKeys := make([]string, 0, len(viewers))

	for _, viewer := range viewers {
		keys := model.ActorMatchKeys(viewer.ActivityPubURL())
		keysOf[viewer.UserID] = keys
		allKeys = append(allKeys, keys...)
	}

	allKeys = uniqueStrings(allKeys)

	if (len(ownerIDs) == 0) || (len(allKeys) == 0) {
		return result, nil
	}

	criteria := exp.In("userId", ownerIDs).AndIn("matchKey", allKeys).AndEqual("action", model.RuleActionBlock)
	rules, err := service.ruleService.QuerySummary(session, criteria)

	if err != nil {
		return nil, derp.Wrap(err, "service.Suggestion.OwnersBlocking", "Querying owners' rules")
	}

	for _, viewer := range viewers {

		if blocking := blockingOwners(rules, keysOf[viewer.UserID], now); len(blocking) > 0 {
			result[viewer.UserID] = blocking
		}
	}

	return result, nil
}

// ViewerExclusions returns, of the provided accounts, which this viewer must not be shown, by the same rules
// that follow suggestions and starter packs apply: `filtered` holds every account an ACTOR or DOMAIN rule of the
// viewer (or of the server) blocks or mutes (filteredActors), and `blocking` every local account that blocks
// the viewer (removeBlockingViewer), both keyed by actor id.  A candidate is local when its LocalUserID is set;
// a remote account's blocks are not visible here.  It reads two queries at most, whatever the number of
// accounts.  The Mastodon Collections routes use it, so a list never shows a viewer an account they shut out.
func (service *Suggestion) ViewerExclusions(session data.Session, viewer *model.User, candidates []model.SuggestionCandidate, now time.Time) (map[string]bool, map[string]bool, error) {

	const location = "service.Suggestion.ViewerExclusions"

	actorIDs := make([]string, 0, len(candidates))

	for _, candidate := range candidates {
		actorIDs = append(actorIDs, candidate.ActorID)
	}

	filtered, err := service.filteredActors(session, viewer.UserID, uniqueStrings(actorIDs), now)

	if err != nil {
		return nil, nil, derp.Wrap(err, location, "Applying the viewer's rules", viewer.UserID)
	}

	allowed, err := service.removeBlockingViewer(session, viewer, slices.Clone(candidates), now)

	if err != nil {
		return nil, nil, derp.Wrap(err, location, "Checking blocks", viewer.UserID)
	}

	kept := make(map[string]bool, len(allowed))

	for _, candidate := range allowed {
		kept[candidate.ActorID] = true
	}

	blocking := make(map[string]bool)

	for _, candidate := range candidates {
		if !kept[candidate.ActorID] {
			blocking[candidate.ActorID] = true
		}
	}

	return filtered, blocking, nil
}

// removeRefusing removes every account that does not want to be suggested.  A local User must be public,
// discoverable, must not have moved, and must not have turned off "Let publications recommend me".  A remote
// account is removed when its stored profile refuses (RefusesRecommendation); one suggested only because the
// User's friends follow it is a machine suggestion, so it also needs a stored profile that is recommendable
// today, and one never read is left out this time, and queued for a read unless it was queued lately.
func (service *Suggestion) removeRefusing(session data.Session, userID primitive.ObjectID, candidates []model.SuggestionCandidate, result *SuggestionList, now time.Time) ([]model.SuggestionCandidate, error) {

	const location = "service.Suggestion.removeRefusing"

	localIDs := make([]string, 0)
	remoteIDs := make([]string, 0)

	for _, candidate := range candidates {
		if service.isLocal(candidate.ActorID) {
			localIDs = append(localIDs, candidate.ActorID)
		} else if _, known := result.Profiles[candidate.ActorID]; !known {
			remoteIDs = append(remoteIDs, candidate.ActorID)
		}
	}

	// Local accounts, loaded whole because they are shown
	localUsers := make(map[string]model.User)

	if len(localIDs) > 0 {

		users, err := service.userService.Query(session, exp.In("profileUrl", localIDs))

		if err != nil {
			return nil, derp.Wrap(err, location, "Querying local Users")
		}

		for _, user := range users {
			localUsers[user.ProfileURL] = user
		}
	}

	// Remote accounts' stored profiles
	if len(remoteIDs) > 0 {

		profiles, err := service.remoteProfileService.QueryByActorIDs(session, remoteIDs)

		if err != nil {
			return nil, derp.Wrap(err, location, "Querying RemoteProfiles")
		}

		for _, profile := range profiles {
			result.Profiles[profile.ActorID] = profile
		}
	}

	unread := make([]string, 0)

	candidates = slices.DeleteFunc(candidates, func(candidate model.SuggestionCandidate) bool {

		if service.isLocal(candidate.ActorID) {
			user, exists := localUsers[candidate.ActorID]
			return !exists || !isSuggestableUser(user, userID)
		}

		profile, known := result.Profiles[candidate.ActorID]

		if known && profile.RefusesRecommendation() {
			return true
		}

		// RULE: A list someone chose by hand may name an account never read; a machine suggestion may not
		if isHandPicked(candidate) {
			return false
		}

		if !known {
			unread = append(unread, candidate.ActorID)
			return true
		}

		return !profile.IsRecommendableAt(now)
	})

	// Queue a read of the next few unread accounts.  Accounts queued lately (by any server) are skipped, so one
	// that can never be read does not hold back the rest.  A failure here costs only the reads, never the list.
	source := model.RemoteProfileSource{Name: suggestionRefreshSourceName, Reason: suggestionRefreshSourceReason}

	if _, err := service.remoteProfileService.QueueUnread(session, unread, source, suggestionMaxQueuedRefreshes, now); err != nil {
		derp.Report(derp.Wrap(err, location, "Queueing unread accounts", userID))
	}

	// Mark the local candidates, and keep their Users for the caller
	for index := range candidates {
		if user, exists := localUsers[candidates[index].ActorID]; exists {
			candidates[index].LocalUserID = user.UserID
			result.Users[user.UserID] = user
		}
	}

	return candidates, nil
}

// isLocal returns TRUE when an actor ID is on this server
func (service *Suggestion) isLocal(actorID string) bool {
	return (actorID != "") && strings.EqualFold(uri.Hostname(actorID), uri.Hostname(service.host))
}

/******************************************
 * Helpers
 ******************************************/

// suggestionMerger keeps one candidate per account, in the order each was first found
type suggestionMerger struct {
	byActor map[string]*model.SuggestionCandidate
	order   []string
}

func newSuggestionMerger() *suggestionMerger {
	return &suggestionMerger{byActor: make(map[string]*model.SuggestionCandidate)}
}

// get returns the candidate for an account, creating it the first time the account is named
func (merger *suggestionMerger) get(actorID string) *model.SuggestionCandidate {

	if candidate, exists := merger.byActor[actorID]; exists {
		return candidate
	}

	candidate := &model.SuggestionCandidate{ActorID: actorID, Sources: make([]string, 0), Order: len(merger.order)}
	merger.byActor[actorID] = candidate
	merger.order = append(merger.order, actorID)
	return candidate
}

// list returns every candidate with at least one reason, in the order each was first found
func (merger *suggestionMerger) list() []model.SuggestionCandidate {

	result := make([]model.SuggestionCandidate, 0, len(merger.order))

	for _, actorID := range merger.order {

		// Every ID in order was added to byActor in get(); the check keeps that invariant explicit
		candidate, exists := merger.byActor[actorID]

		if !exists || (candidate == nil) || (actorID == "") || !candidate.HasReason() {
			continue
		}

		candidate.Sources = model.SuggestionSources(candidate.Sources)
		result = append(result, *candidate)
	}

	return result
}

// suggestionMaxInterestSpellings bounds the spellings one interest query asks the database for
const suggestionMaxInterestSpellings = 600

// suggestionInterests is the User's followed hashtags, as interest matching reads them: each normalized value
// mapped to the User's own spelling and to its topic (model.CanonicalTopic), in the User's follow order (newest
// first).  Matching goes through the topic thesaurus, so a followed #MachineLearning matches a featured #AI.
type suggestionInterests struct {
	names   map[string]string // NormalizeHashtag value => the User's spelling
	order   map[string]int    // NormalizeHashtag value => its place in the User's follows
	topicOf map[string]string // NormalizeHashtag value => its topic (model.CanonicalTopic)
	values  []string          // NormalizeHashtag values, in the User's follow order
}

// newSuggestionInterests reads the User's TagFollows (newest first, as TagFollow.QueryByUser returns them)
func newSuggestionInterests(follows []model.TagFollow) suggestionInterests {

	result := suggestionInterests{
		names:   make(map[string]string, len(follows)),
		order:   make(map[string]int, len(follows)),
		topicOf: make(map[string]string, len(follows)),
		values:  make([]string, 0, len(follows)),
	}

	for _, follow := range follows {

		value, ok := model.NormalizeHashtag(follow.Value)

		if !ok {
			continue
		}

		if _, exists := result.names[value]; exists {
			continue
		}

		name := strings.TrimLeft(strings.TrimSpace(follow.Name), "#＃")

		if name == "" {
			name = value
		}

		result.names[value] = name
		result.order[value] = len(result.values)
		result.topicOf[value] = model.CanonicalTopic(value)
		result.values = append(result.values, value)
	}

	return result
}

// isEmpty returns TRUE when the User follows no hashtag that can be matched
func (interests suggestionInterests) isEmpty() bool {
	return len(interests.values) == 0
}

// spellings returns every spelling a stored tag may have for the User's followed hashtags: the normalized value,
// the User's own spelling, model.ToToken of it (which RemoteProfile.FeaturedTags and SearchTags use, and which
// keeps hyphens that NormalizeHashtag drops), every name the thesaurus knows its topic by, and every name of
// each related topic, at most suggestionMaxInterestSpellings.  It only widens the query; match decides.
func (interests suggestionInterests) spellings() []string {

	result := make([]string, 0, len(interests.values)*3)

	for _, value := range interests.values {
		name := interests.names[value]
		result = append(result, value, name, model.ToToken(name))
		result = append(result, model.TopicSpellings(value)...)
	}

	for _, value := range interests.values {
		for _, related := range model.RelatedTopics(value) {
			result = append(result, model.TopicSpellings(related)...)
		}
	}

	result = uniqueStrings(result)

	if len(result) > suggestionMaxInterestSpellings {
		result = result[:suggestionMaxInterestSpellings]
	}

	return result
}

// match returns the User's spelling of each followed hashtag whose topic is one of the provided tags' topics
// (the same tag, or a synonym: full weight), each once, in the User's follow order (newest first)
func (interests suggestionInterests) match(tags []string) []string {
	full, _ := interests.matchWeighted(tags)
	return full
}

// matchWeighted returns the User's spelling of each followed hashtag that the provided tags match: those whose
// topic is the same (model.TopicMatchFull), and, apart, those whose topic is only related
// (model.TopicMatchRelated) and not also matched in full.  Each list is in the User's follow order.
func (interests suggestionInterests) matchWeighted(tags []string) ([]string, []string) {

	weight := make(map[string]int, len(interests.values))

	for _, tag := range tags {

		topic := model.CanonicalTopic(tag)

		if topic == "" {
			continue
		}

		for _, value := range interests.values {
			weight[value] = max(weight[value], model.TopicWeight(topic, interests.topicOf[value]))
		}
	}

	full := make([]string, 0)
	related := make([]string, 0)

	for _, value := range interests.values {

		switch weight[value] {

		case model.TopicMatchFull:
			full = append(full, interests.names[value])

		case model.TopicMatchRelated:
			related = append(related, interests.names[value])
		}
	}

	return full, related
}

// suggestionPublications returns the publications among the User's followed and subscribed local accounts,
// ordered by name (then ID), at most suggestionMaxPublications of them
func suggestionPublications(users []model.User, userID primitive.ObjectID) []model.User {

	result := make([]model.User, 0)

	for _, user := range users {
		if user.IsPublication() && user.IsPublic && (user.UserID != userID) {
			result = append(result, user)
		}
	}

	slices.SortStableFunc(result, func(a model.User, b model.User) int {
		if order := strings.Compare(strings.ToLower(publicationName(a)), strings.ToLower(publicationName(b))); order != 0 {
			return order
		}
		return strings.Compare(a.UserID.Hex(), b.UserID.Hex())
	})

	if len(result) > suggestionMaxPublications {
		result = result[:suggestionMaxPublications]
	}

	return result
}

// publicationName returns the name a publication is shown by
func publicationName(user model.User) string {

	if name := strings.TrimSpace(user.DisplayName); name != "" {
		return name
	}

	return user.Username
}

// countFriendFollows counts, for each followed account, how many different friends follow it
func countFriendFollows(rows []model.Following) map[string]int {

	seen := make(map[string]map[primitive.ObjectID]bool)

	for _, row := range rows {

		actorID := followingActorID(row)

		if actorID == "" {
			continue
		}

		if seen[actorID] == nil {
			seen[actorID] = make(map[primitive.ObjectID]bool)
		}

		seen[actorID][row.UserID] = true
	}

	result := make(map[string]int, len(seen))

	for actorID, followers := range seen {
		result[actorID] = len(followers)
	}

	return result
}

// followingActorID returns the actor a Following names: its computer-facing URL, or its human-facing URL
func followingActorID(following model.Following) string {

	if following.ProfileURL != "" {
		return following.ProfileURL
	}

	return following.URL
}

// blockingOwners returns the owners of the rules that block an actor with these match keys today.  Each owner's
// rules are judged alone, and an admin-tier rule (no owner) is never counted, because it is no candidate's own.
func blockingOwners(rules []model.RuleSummary, keys []string, now time.Time) map[primitive.ObjectID]bool {

	byOwner := make(map[primitive.ObjectID][]model.RuleSummary)

	for _, rule := range rules {
		if !rule.UserID.IsZero() {
			byOwner[rule.UserID] = append(byOwner[rule.UserID], rule)
		}
	}

	result := make(map[primitive.ObjectID]bool, len(byOwner))

	for ownerID, ownerRules := range byOwner {
		if model.NewRuleDispositionForKeys(keys, ownerRules, now.Unix()).IsBlocked() {
			result[ownerID] = true
		}
	}

	return result
}

// isSuggestableUser returns TRUE for a local User who may be suggested to another
func isSuggestableUser(user model.User, viewerID primitive.ObjectID) bool {
	return (user.UserID != viewerID) &&
		user.IsPublic &&
		user.IsDiscoverable &&
		!user.NoRecommend &&
		(user.MovedTo == "") &&
		!user.IsDeleted()
}

// isHandPicked returns TRUE when a person chose the candidate: the site's staff, or a publication
func isHandPicked(candidate model.SuggestionCandidate) bool {
	return candidate.HasSource(model.SuggestionSourceFeatured) || (len(candidate.RecommendedBy) > 0)
}

// uniqueStrings returns the non-empty values, each once, in their first order
func uniqueStrings(values []string) []string {

	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))

	for _, value := range values {
		if (value != "") && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}

	return result
}

// applyCandidateLanguages records each candidate's languages and how they compare with the reader's, from what
// was already loaded (a local User's PreferredLanguages, a remote account's stored RemoteProfile), so it costs
// no query.  A candidate whose languages are not known is neutral.  Only a strict filter removes anyone: then
// every candidate not known to match is left out.
func applyCandidateLanguages(candidates []model.SuggestionCandidate, result *SuggestionList, filter model.LanguageFilter) []model.SuggestionCandidate {

	for index := range candidates {

		candidate := &candidates[index]

		if candidate.IsLocal() {
			if user, exists := result.Users[candidate.LocalUserID]; exists {
				candidate.Languages = user.PreferredLanguages()
			}
		} else if profile, exists := result.Profiles[candidate.ActorID]; exists {
			candidate.Languages = slices.Clone(profile.Languages)
		}

		candidate.LanguageMatch = filter.Match(candidate.Languages)
	}

	return slices.DeleteFunc(candidates, func(candidate model.SuggestionCandidate) bool {
		return !filter.Allows(candidate.LanguageMatch)
	})
}
