package service

import (
	"slices"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Bounds on one read of every save, so a domain with a great many saves never loads them all at once
const (
	savedMemberPageSize = 500   // Saves read per query
	savedMemberMaxSaves = 10000 // Saves read in one call to MemberActors; anything past this waits for a later cycle
)

// SavedMember is one account that at least one saved Collection features right now
type SavedMember struct {
	ActorID string              // The account's actor id (a URL)
	Sources []SavedMemberSource // The saved Collections that feature it, in the order they were found
}

// SavedMemberSource is one saved Collection that features a member, and the Users who saved it
type SavedMemberSource struct {
	CollectionID string               // The Collection's id: its owner's UserID, as lowercase hex
	OwnerID      primitive.ObjectID   // The Collection's owner
	SaverIDs     []primitive.ObjectID // The Users who saved the Collection
}

// MemberActors returns every account that a saved Collection features, and for each one the Collections that
// feature it and the Users who saved those Collections.  Membership is decided now, not when the Collection was
// saved: an owner who went private, moved, or was deleted contributes nothing, and a row counts only while
// Recommendation.AuthorizedMembers says so (visible to others, and the account's FEP-7aa9 consent is
// AUTHORIZED).  An account named by several Collections appears once, with every Collection that names it.
//
// One call reads at most savedMemberMaxSaves saves, in pages.  Past that, the rest are left for a later call
// and a warning is logged, so the cost of one pass stays bounded however many saves exist.
func (service *SavedCollection) MemberActors(session data.Session) ([]SavedMember, error) {

	const location = "service.SavedCollection.MemberActors"

	savers, order, err := service.scanSaves(session)

	if err != nil {
		return nil, derp.Wrap(err, location, "Reading saved Collections")
	}

	byActor := make(map[string]*SavedMember)

	for _, collectionID := range order {

		ownerID, err := primitive.ObjectIDFromHex(collectionID)

		if err != nil {
			continue
		}

		owner := model.NewUser()

		if err := service.userService.LoadByID(session, ownerID, &owner); err != nil {

			// A deleted or missing owner has no Collection, and the rest of the pass does not depend on it
			if derp.IsNotFound(err) {
				continue
			}

			return nil, derp.Wrap(err, location, "Loading Collection owner", collectionID)
		}

		items, found, err := service.recommendationService.AuthorizedMembers(session, &owner)

		if err != nil {
			return nil, derp.Wrap(err, location, "Reading Collection members", collectionID)
		}

		if !found {
			continue
		}

		for _, item := range items {

			member, exists := byActor[item.ActorID]

			if !exists {
				member = &SavedMember{ActorID: item.ActorID}
				byActor[item.ActorID] = member
			}

			// A list names an account once, but the unique index only covers live rows, so be sure
			if slices.ContainsFunc(member.Sources, func(source SavedMemberSource) bool { return source.CollectionID == collectionID }) {
				continue
			}

			member.Sources = append(member.Sources, SavedMemberSource{
				CollectionID: collectionID,
				OwnerID:      ownerID,
				SaverIDs:     slices.Clone(savers[collectionID]),
			})
		}
	}

	result := make([]SavedMember, 0, len(byActor))

	for _, member := range byActor {
		result = append(result, *member)
	}

	slices.SortFunc(result, func(a, b SavedMember) int {
		return strings.Compare(a.ActorID, b.ActorID)
	})

	return result, nil
}

// scanSaves reads saved Collections oldest first and groups the Users by Collection.  It also returns the
// Collection ids in the order they were first seen.
func (service *SavedCollection) scanSaves(session data.Session) (map[string][]primitive.ObjectID, []string, error) {

	const location = "service.SavedCollection.scanSaves"

	savers := make(map[string][]primitive.ObjectID)
	order := make([]string, 0)

	var last primitive.ObjectID
	read := 0

	for read < savedMemberMaxSaves {

		var criteria exp.Expression = exp.All()

		if !last.IsZero() {
			criteria = exp.GreaterThan("_id", last)
		}

		rows := make([]model.SavedCollection, 0, savedMemberPageSize)

		if err := service.collection(session).Query(&rows, criteria, option.SortAsc("_id"), option.MaxRows(savedMemberPageSize)); err != nil {
			return nil, nil, derp.Wrap(err, location, "Querying saved Collections")
		}

		for _, row := range rows {

			last = row.SavedCollectionID

			collectionID, ok := NormalizeCollectionID(row.CollectionID)

			if !ok || row.UserID.IsZero() {
				continue
			}

			if _, seen := savers[collectionID]; !seen {
				order = append(order, collectionID)
			}

			if !slices.Contains(savers[collectionID], row.UserID) {
				savers[collectionID] = append(savers[collectionID], row.UserID)
			}
		}

		read += len(rows)

		if len(rows) < savedMemberPageSize {
			return savers, order, nil
		}
	}

	log.Warn().Int("saves", read).Msg("service.SavedCollection.scanSaves: stopped at the per-pass limit; later saves wait for the next pass")
	return savers, order, nil
}

// savedMemberMaxOwners bounds how many Collections SourcesFor looks at for one account.  An account that more
// publications than this list is read for the first ones only; the rest wait for a later change in the data.
const savedMemberMaxOwners = 1000

// SourcesFor returns the saved Collections that feature one account right now, and the Users who saved each.
// It answers the same question as MemberActors for a single account, without scanning every save, so the task
// that reads one account can check what it is about to do.  Membership is decided as MemberActors decides it:
// by Recommendation.AuthorizedMembers, at the moment of the call.
func (service *SavedCollection) SourcesFor(session data.Session, actorID string) ([]SavedMemberSource, error) {

	const location = "service.SavedCollection.SourcesFor"

	rows, err := service.recommendationService.Query(session, exp.Equal("actorId", actorID).AndEqual("removedDate", 0), option.MaxRows(savedMemberMaxOwners))

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying Recommendations", actorID)
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(rows))

	for _, row := range rows {
		if !row.UserID.IsZero() && !slices.Contains(ownerIDs, row.UserID) {
			ownerIDs = append(ownerIDs, row.UserID)
		}
	}

	slices.SortFunc(ownerIDs, func(a, b primitive.ObjectID) int { return strings.Compare(a.Hex(), b.Hex()) })

	result := make([]SavedMemberSource, 0, len(ownerIDs))

	for _, ownerID := range ownerIDs {

		saverIDs, err := service.saversOf(session, ownerID.Hex())

		if err != nil {
			return nil, derp.Wrap(err, location, "Reading savers", ownerID)
		}

		// A Collection nobody saved is not worth the membership check
		if len(saverIDs) == 0 {
			continue
		}

		owner := model.NewUser()

		if err := service.userService.LoadByID(session, ownerID, &owner); err != nil {

			if derp.IsNotFound(err) {
				continue
			}

			return nil, derp.Wrap(err, location, "Loading Collection owner", ownerID)
		}

		items, found, err := service.recommendationService.AuthorizedMembers(session, &owner)

		if err != nil {
			return nil, derp.Wrap(err, location, "Reading Collection members", ownerID)
		}

		if !found || !slices.ContainsFunc(items, func(item model.RecommendationItem) bool { return item.ActorID == actorID }) {
			continue
		}

		result = append(result, SavedMemberSource{CollectionID: ownerID.Hex(), OwnerID: ownerID, SaverIDs: saverIDs})
	}

	return result, nil
}

// saversOf returns the Users who saved one Collection, reading at most savedMemberMaxSaves of them
func (service *SavedCollection) saversOf(session data.Session, collectionID string) ([]primitive.ObjectID, error) {

	rows := make([]model.SavedCollection, 0, savedMemberPageSize)

	if err := service.collection(session).Query(&rows, exp.Equal("collectionId", collectionID), option.Fields("userId"), option.SortAsc("_id"), option.MaxRows(savedMemberMaxSaves)); err != nil {
		return nil, derp.Wrap(err, "service.SavedCollection.saversOf", "Querying saved Collections", collectionID)
	}

	result := make([]primitive.ObjectID, 0, len(rows))
	seen := make(map[primitive.ObjectID]bool, len(rows))

	for _, row := range rows {
		if !row.UserID.IsZero() && !seen[row.UserID] {
			seen[row.UserID] = true
			result = append(result, row.UserID)
		}
	}

	return result, nil
}
