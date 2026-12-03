package service

import (
	"slices"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Bounds on the work one request for starter packs may do.  Every query is capped, so the cost never grows
// with the number of publications on the server or the number of hashtags the User follows.
const (
	StarterPacksMax              = 20 // The most packs one request returns
	starterPackMaxPublications   = 50 // Publications read per query (by profile hashtag, and by list topic)
	starterPackMaxInterestTags   = suggestionMaxInterestTags
	starterPackRecommendsMaxRows = starterPackMaxPublications * 2 * RecommendationMaxPerOwner
	starterPackMaxRemotePacks    = 30  // Remote packs read (fedidevs.com lists about 30 on the page it lets crawlers read)
	starterPackMaxRemoteMembers  = 100 // Members of each remote pack whose profiles are read
)

// StarterPackList is the result of StarterPacks: the packs, best first, and the records needed to describe
// their members
type StarterPackList struct {
	Packs    []model.StarterPack               // Every pack, best first
	Users    map[primitive.ObjectID]model.User // The local Users among the members
	Profiles map[string]model.RemoteProfile    // The stored profiles of remote members, when read
	Items    map[string]model.RecommendationItem
}

// StarterPacks returns the Recommends lists whose topics match hashtags the User follows (the newest
// starterPackMaxInterestTags of them), best first, at most maxPacks of them.  A list's topics are its own topic
// when the owner chose one, and otherwise the publication's featured hashtags (User.StarterPackTopics).  Only a
// public, discoverable publication's list is offered, never the User's own, nor one whose owner the User blocks
// or mutes, nor one whose owner blocks the User.  Each pack holds only the rows anyone may see
// (Recommendation.QueryVisible for a non-owner), less every account removeExcluded leaves out of follow
// suggestions, so a pack never shows an account a follow suggestion could not.  A pack left with no member is
// not offered.  Packs other websites publish (RemotePack, read by discovery) are offered too while the Domain
// reads their source, with topics inferred from their members (remoteStarterPacks).  The reader's languages
// (languages) rank packs as relevant by topic, a known match first and a known other language last, and remove
// any only when Strict.  It writes nothing, and fetches or queues no account.
func (service *Suggestion) StarterPacks(session data.Session, user *model.User, maxPacks int, now time.Time, includeUntopiced bool, languages model.LanguageFilter) (StarterPackList, error) {

	const location = "service.Suggestion.StarterPacks"

	result := StarterPackList{
		Packs:    make([]model.StarterPack, 0),
		Users:    make(map[primitive.ObjectID]model.User),
		Profiles: make(map[string]model.RemoteProfile),
		Items:    make(map[string]model.RecommendationItem),
	}

	maxPacks = min(max(maxPacks, 0), StarterPacksMax)

	if (maxPacks == 0) || (service.tagFollowService == nil) {
		return result, nil
	}

	// The User's followed hashtags, newest first
	follows, err := service.tagFollowService.QueryByUser(session, user.UserID, exp.All(), option.MaxRows(starterPackMaxInterestTags))

	if err != nil {
		return result, derp.Wrap(err, location, "Loading followed hashtags", user.UserID)
	}

	interests := newSuggestionInterests(follows)

	if interests.isEmpty() {
		return result, nil
	}

	// Publications whose list's topics match
	packs, err := service.starterPackOwners(session, user, interests, now)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading publications", user.UserID)
	}

	// Packs other websites publish, whose members' featured hashtags match
	remotePacks, err := service.remoteStarterPacks(session, interests, &result, now, includeUntopiced)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading remote packs", user.UserID)
	}

	if (len(packs) == 0) && (len(remotePacks) == 0) {
		return result, nil
	}

	byOwner, merger, err := service.starterPackRows(session, packs, &result)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading Recommends lists", user.UserID)
	}

	// A remote pack's members are machine suggestions: each has a stored profile that may be recommended
	// today (remoteStarterPacks), and none carries a reason a person gave, so removeRefusing holds it to
	// IsRecommendableAt.  An account a local list also names keeps that list's reason.
	candidates := merger.list()
	listed := make(map[string]bool, len(candidates))

	for _, candidate := range candidates {
		listed[candidate.ActorID] = true
	}

	for _, pack := range remotePacks {
		for _, member := range pack.Members {
			if !listed[member.ActorID] {
				listed[member.ActorID] = true
				candidates = append(candidates, model.SuggestionCandidate{ActorID: member.ActorID, Sources: make([]string, 0), Order: len(candidates)})
			}
		}
	}

	// The members anyone may be shown, by the same rules as follow suggestions
	followed, _, err := service.followedActors(session, user.UserID)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading follows", user.UserID)
	}

	suggestionList := SuggestionList{
		Users:    result.Users,
		Profiles: result.Profiles,
	}

	candidates, err = service.removeExcluded(session, user, candidates, followed, &suggestionList, now)

	if err != nil {
		return result, derp.Wrap(err, location, "Removing excluded accounts", user.UserID)
	}

	allowed := make(map[string]model.SuggestionCandidate, len(candidates))

	for _, candidate := range candidates {
		allowed[candidate.ActorID] = candidate
	}

	// Each local list's members, in its owner's order
	for index := range packs {

		items := byOwner[packs[index].Owner.UserID]
		sortRecommendationItems(items)

		members := make([]model.SuggestionCandidate, 0, len(items))

		for _, item := range items {
			if candidate, ok := allowed[item.ActorID]; ok {
				candidate.RecommendedBy = []primitive.ObjectID{packs[index].Owner.UserID}
				members = append(members, candidate)
			}
		}

		packs[index].Members = members
	}

	// Each remote pack's members, in its page's order
	for index := range remotePacks {

		members := make([]model.SuggestionCandidate, 0, len(remotePacks[index].Members))

		for _, member := range remotePacks[index].Members {
			if candidate, ok := allowed[member.ActorID]; ok {
				candidate.RecommendedBy = nil
				members = append(members, candidate)
			}
		}

		remotePacks[index].Members = members
	}

	packs = append(packs, remotePacks...)

	for index := range packs {
		packs[index].LanguageMatch = languages.Match(packs[index].Languages)
	}

	packs = slices.DeleteFunc(packs, func(pack model.StarterPack) bool {
		return (len(pack.Members) == 0) || !languages.Allows(pack.LanguageMatch)
	})

	result.Packs = rankStarterPacks(packs, maxPacks)
	return result, nil
}

// starterPackRows reads every visible row of the local lists, in one query, and their consent in one more,
// grouped by owner, with each row's account in the merger as recommended by its owner
func (service *Suggestion) starterPackRows(session data.Session, packs []model.StarterPack, result *StarterPackList) (map[primitive.ObjectID][]model.RecommendationItem, *suggestionMerger, error) {

	const location = "service.Suggestion.starterPackRows"

	byOwner := make(map[primitive.ObjectID][]model.RecommendationItem, len(packs))
	merger := newSuggestionMerger()

	if len(packs) == 0 {
		return byOwner, merger, nil
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(packs))

	for _, pack := range packs {
		ownerIDs = append(ownerIDs, pack.Owner.UserID)
	}

	rows, err := service.recommendationService.Query(session,
		exp.In("userId", ownerIDs).AndEqual("removedDate", 0),
		option.MaxRows(starterPackRecommendsMaxRows),
	)

	if err != nil {
		return nil, nil, derp.Wrap(err, location, "Querying Recommendations")
	}

	actors, err := service.recommendationService.recommendedActors(session, rows)

	if err != nil {
		return nil, nil, derp.Wrap(err, location, "Checking recommended accounts")
	}

	for _, item := range visibleRecommendations(rows, actors, false) {
		byOwner[item.UserID] = append(byOwner[item.UserID], item)
		merger.get(item.ActorID).AddRecommendedBy(item.UserID)

		if _, exists := result.Items[item.ActorID]; !exists {
			result.Items[item.ActorID] = item
		}
	}

	return byOwner, merger, nil
}

// remoteStarterPacks returns a pack for each RemotePack that the Domain still reads (its source is in
// Domain.DiscoverySources) and that its source listed within model.RemotePackMaxAge, at most
// starterPackMaxRemotePacks, whose topics match the User's followed hashtags.  A remote pack's topics are those
// its name and description name (model.DeriveTopics, stored by discovery), or, when they name none, those
// inferred from its members' featured hashtags (model.InferStarterPackTopics).  A pack with no topic either way
// is offered only with includeUntopiced, ranked after every match.  Its members
// are the accounts whose stored profile, found by handle, may be recommended today; every other member, one
// never read included, is left out, and nothing is queued (discovery already queued each member).  Each
// member's profile goes into result.Profiles.
func (service *Suggestion) remoteStarterPacks(session data.Session, interests suggestionInterests, result *StarterPackList, now time.Time, includeUntopiced bool) ([]model.StarterPack, error) {

	const location = "service.Suggestion.remoteStarterPacks"

	packs := make([]model.StarterPack, 0)

	if (service.domainService == nil) || !slices.Contains(service.domainService.Cached().DiscoverySources(), model.DiscoverySourceFediDevs) {
		return packs, nil
	}

	remotePacks, err := service.remoteProfileService.QueryRemotePacks(session, model.DiscoverySourceFediDevs, now, starterPackMaxRemotePacks)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying RemotePacks")
	}

	if len(remotePacks) == 0 {
		return packs, nil
	}

	handles := make([]string, 0)

	for index := range remotePacks {
		members := remotePacks[index].Members
		remotePacks[index].Members = members[:min(len(members), starterPackMaxRemoteMembers)]
		handles = append(handles, remotePacks[index].Members...)
	}

	profiles, err := service.remoteProfileService.QueryByHandles(session, uniqueStrings(handles))

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying members' profiles")
	}

	byHandle := make(map[string]model.RemoteProfile, len(profiles))

	for _, profile := range profiles {
		if (profile.ActorID != "") && profile.IsRecommendableAt(now) {
			byHandle[profile.Handle] = profile
		}
	}

	for index := range remotePacks {

		remotePack := &remotePacks[index]
		members := make([]model.SuggestionCandidate, 0, len(remotePack.Members))
		memberTags := make([][]string, 0, len(remotePack.Members))
		memberLanguages := make([][]string, 0, len(remotePack.Members))

		for _, member := range remotePack.Members {

			profile, ok := byHandle[member]

			if !ok {
				continue
			}

			members = append(members, model.SuggestionCandidate{ActorID: profile.ActorID})
			memberTags = append(memberTags, profile.FeaturedTags)
			memberLanguages = append(memberLanguages, profile.Languages)
			result.Profiles[profile.ActorID] = profile
		}

		if len(members) == 0 {
			continue
		}

		// The topics its name and description name come first; only a pack they name none for falls back
		// to its members' featured hashtags
		starterPack := model.StarterPack{Remote: remotePack, Members: members}

		if len(remotePack.Topics) > 0 {
			starterPack.Topics = slices.Clone(remotePack.Topics)
			starterPack.TopicsDerived = remotePack.TopicsDerived
		} else if inferred := model.InferStarterPackTopics(memberTags); len(inferred) > 0 {
			starterPack.Topics = inferred
			starterPack.TopicsInferred = true
		}

		// The languages its page names, and otherwise those most of its members write in
		if languages := model.NormalizeLanguages(remotePack.Languages, model.PackLanguagesMax); len(languages) > 0 {
			starterPack.Languages = languages
			starterPack.LanguagesFrom = model.StarterPackLanguagesFromSource
		} else if inferred := model.InferPackLanguages(memberLanguages); len(inferred) > 0 {
			starterPack.Languages = inferred
			starterPack.LanguagesFrom = model.StarterPackLanguagesFromMembers
		}

		starterPack.MatchedTags, starterPack.RelatedTags = interests.matchWeighted(starterPack.Topics)

		switch {

		// A pack whose topics match, in full or through a related topic, is offered
		case (len(starterPack.MatchedTags) > 0) || (len(starterPack.RelatedTags) > 0):

		// A pack with no topic at all is offered only on request, after every match
		case includeUntopiced && (len(starterPack.Topics) == 0):
			starterPack.MatchedTags = make([]string, 0)

		default:
			continue
		}

		packs = append(packs, starterPack)
	}

	return packs, nil
}

// starterPackOwners returns a pack (with no members yet) for each publication whose list's topics match one of
// the User's followed hashtags, other than the User themself, and only for a publication that is public,
// discoverable, and has not moved, and that the User does not block or mute and that does not block the User.
// It reads at most starterPackMaxPublications by profile hashtag and as many by list topic, both without regard
// to case (idx_User_Hashtags, idx_User_RecommendsTopic); the topics then decide (StarterPackTopics).
func (service *Suggestion) starterPackOwners(session data.Session, user *model.User, interests suggestionInterests, now time.Time) ([]model.StarterPack, error) {

	const location = "service.Suggestion.starterPackOwners"

	spellings := interests.spellings()

	// A topic is stored as its owner typed it, which may begin with "#"
	topicSpellings := slices.Clone(spellings)

	for _, spelling := range spellings {
		topicSpellings = append(topicSpellings, "#"+spelling)
	}

	owners := make([]model.User, 0)
	seen := make(map[primitive.ObjectID]bool)

	for _, match := range []exp.Expression{
		exp.In("hashtags", spellings),
		exp.In("recommendsTopic", topicSpellings),
	} {

		// RULE: Only publications keep a Recommends list.  Filtering here, not only in isStarterPackOwner,
		// keeps the capped query from filling up with the many other Users whose profile hashtags match.
		criteria := exp.Equal("isPublic", true).
			AndEqual("isDiscoverable", true).
			AndNotEqual("_id", user.UserID).
			AndIn("accountType", model.PublicationAccountTypes()).
			And(match)

		users, err := service.userService.Query(session, criteria,
			option.CaseSensitive(false),
			option.SortAsc("_id"),
			option.MaxRows(starterPackMaxPublications),
		)

		if err != nil {
			return nil, derp.Wrap(err, location, "Querying publications")
		}

		for _, owner := range users {
			if !seen[owner.UserID] {
				seen[owner.UserID] = true
				owners = append(owners, owner)
			}
		}
	}

	packs := make([]model.StarterPack, 0, len(owners))

	for _, owner := range owners {

		if !isStarterPackOwner(owner, user.UserID) {
			continue
		}

		topics := owner.StarterPackTopics()
		matched, related := interests.matchWeighted(topics)

		if (len(matched) == 0) && (len(related) == 0) {
			continue
		}

		pack := model.StarterPack{Owner: owner, Topics: topics, MatchedTags: matched, RelatedTags: related}

		// The list's own language, when its owner set one, and otherwise the languages its owner reads
		if language := owner.RecommendsLanguageCode(); language != "" {
			pack.Languages = []string{language}
			pack.LanguagesFrom = model.StarterPackLanguagesFromList
		} else if languages := owner.PreferredLanguages(); len(languages) > 0 {
			pack.Languages = languages
			pack.LanguagesFrom = model.StarterPackLanguagesFromOwner
		}

		packs = append(packs, pack)
	}

	if len(packs) == 0 {
		return packs, nil
	}

	// RULE: A list whose owner the User blocks or mutes is not offered, nor one whose owner blocks the User
	ownerActors := make([]string, 0, len(packs))
	ownerCandidates := make([]model.SuggestionCandidate, 0, len(packs))

	for _, pack := range packs {
		ownerActors = append(ownerActors, pack.Owner.ActivityPubURL())
		ownerCandidates = append(ownerCandidates, model.SuggestionCandidate{ActorID: pack.Owner.ActivityPubURL(), LocalUserID: pack.Owner.UserID})
	}

	filtered, err := service.filteredActors(session, user.UserID, ownerActors, now)

	if err != nil {
		return nil, derp.Wrap(err, location, "Applying rules to publications", user.UserID)
	}

	unblocked, err := service.removeBlockingViewer(session, user, ownerCandidates, now)

	if err != nil {
		return nil, derp.Wrap(err, location, "Checking publications' blocks", user.UserID)
	}

	allowed := make(map[primitive.ObjectID]bool, len(unblocked))

	for _, candidate := range unblocked {
		allowed[candidate.LocalUserID] = !filtered[candidate.ActorID]
	}

	return slices.DeleteFunc(packs, func(pack model.StarterPack) bool {
		return !allowed[pack.Owner.UserID]
	}), nil
}

// isStarterPackOwner returns TRUE for a local User whose Recommends list may be offered to another User: a
// publication that is public and discoverable (a pack is a recommendation surface, which is what discoverable
// consents to), has not moved, and is not the viewer
func isStarterPackOwner(owner model.User, viewerID primitive.ObjectID) bool {
	return (owner.UserID != viewerID) &&
		owner.IsPublication() &&
		owner.IsPublic &&
		owner.IsDiscoverable &&
		(owner.MovedTo == "") &&
		!owner.IsDeleted()
}

// rankStarterPacks sorts the packs best first (model.CompareStarterPacks) and keeps at most maxPacks
func rankStarterPacks(packs []model.StarterPack, maxPacks int) []model.StarterPack {

	slices.SortStableFunc(packs, model.CompareStarterPacks)

	if len(packs) > maxPacks {
		packs = packs[:maxPacks]
	}

	return packs
}

// sortRecommendationItems puts a list's rows in its owner's order: rank, then ID, as sortRecommendations does
func sortRecommendationItems(items []model.RecommendationItem) {
	slices.SortStableFunc(items, func(a model.RecommendationItem, b model.RecommendationItem) int {
		if a.Rank != b.Rank {
			return a.Rank - b.Rank
		}
		return strings.Compare(a.RecommendationID.Hex(), b.RecommendationID.Hex())
	})
}
