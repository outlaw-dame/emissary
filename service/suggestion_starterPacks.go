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
// not offered.  It reads and writes nothing else: no account is fetched or queued.
func (service *Suggestion) StarterPacks(session data.Session, user *model.User, maxPacks int, now time.Time) (StarterPackList, error) {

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

	if len(packs) == 0 {
		return result, nil
	}

	// Every visible row of every one of those lists, in one query, and their consent in one more
	ownerIDs := make([]primitive.ObjectID, 0, len(packs))

	for _, pack := range packs {
		ownerIDs = append(ownerIDs, pack.Owner.UserID)
	}

	rows, err := service.recommendationService.Query(session,
		exp.In("userId", ownerIDs).AndEqual("removedDate", 0),
		option.MaxRows(starterPackRecommendsMaxRows),
	)

	if err != nil {
		return result, derp.Wrap(err, location, "Querying Recommendations")
	}

	actors, err := service.recommendationService.recommendedActors(session, rows)

	if err != nil {
		return result, derp.Wrap(err, location, "Checking recommended accounts")
	}

	byOwner := make(map[primitive.ObjectID][]model.RecommendationItem, len(packs))
	merger := newSuggestionMerger()

	for _, item := range visibleRecommendations(rows, actors, false) {
		byOwner[item.UserID] = append(byOwner[item.UserID], item)
		merger.get(item.ActorID).AddRecommendedBy(item.UserID)

		if _, exists := result.Items[item.ActorID]; !exists {
			result.Items[item.ActorID] = item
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

	candidates, err := service.removeExcluded(session, user, merger.list(), followed, &suggestionList, now)

	if err != nil {
		return result, derp.Wrap(err, location, "Removing excluded accounts", user.UserID)
	}

	allowed := make(map[string]model.SuggestionCandidate, len(candidates))

	for _, candidate := range candidates {
		allowed[candidate.ActorID] = candidate
	}

	// Each pack's members, in its owner's order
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

	packs = slices.DeleteFunc(packs, func(pack model.StarterPack) bool {
		return len(pack.Members) == 0
	})

	result.Packs = rankStarterPacks(packs, maxPacks)
	return result, nil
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

		criteria := exp.Equal("isPublic", true).
			AndEqual("isDiscoverable", true).
			AndNotEqual("_id", user.UserID).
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
		matched := interests.match(topics)

		if len(matched) == 0 {
			continue
		}

		packs = append(packs, model.StarterPack{Owner: owner, Topics: topics, MatchedTags: matched})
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
