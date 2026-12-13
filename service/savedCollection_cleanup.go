package service

import (
	"slices"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// savedCollectionCleanupChunk is how many Users one cleanup statement names.  A Collection can have thousands
// of savers, and each statement carries them as one $in, so they go in slices.
const savedCollectionCleanupChunk = 500

// collectionReconcileMax is how many saved Collections one Index cycle checks for members that dropped out.  The
// cycles take turns, so every Collection is checked within a few cycles however many there are.
const collectionReconcileMax = 200

// removeFromFeeds takes a Collection off the NewsItems of these Users (see queries.NewsFeedRemoveCollection), in
// slices.  `keep` names the accounts the Collection still carries, whose posts stay.  It returns how many items
// were deleted.  Every statement names its Users, so no one else's feed is touched.
func (service *SavedCollection) removeFromFeeds(session data.Session, userIDs []primitive.ObjectID, collectionID string, keep []string) (int64, error) {

	const location = "service.SavedCollection.removeFromFeeds"

	now := time.Now().UnixMilli()
	var total int64

	for start := 0; start < len(userIDs); start += savedCollectionCleanupChunk {

		chunk := userIDs[start:min(start+savedCollectionCleanupChunk, len(userIDs))]
		removed, err := queries.NewsFeedRemoveCollection(session.Context(), session.Collection("NewsFeed"), chunk, collectionID, keep, now)

		if err != nil {
			return total, derp.Wrap(err, location, "Removing Collection from feeds", collectionID)
		}

		total += removed
	}

	return total, nil
}

// removeMemberPosts takes one account's posts off the feeds of everyone who saved a Collection that features it,
// for an account that withdrew (its own document says so) while its stored profile still lists it.  Each
// Collection keeps the posts of its other members.
func (service *SavedCollection) removeMemberPosts(session data.Session, sources []SavedMemberSource, actorID string) error {

	const location = "service.SavedCollection.removeMemberPosts"

	for _, source := range sources {

		members, err := service.currentMembers(session, source.OwnerID)

		if err != nil {
			return derp.Wrap(err, location, "Reading members", source.CollectionID)
		}

		others := slices.DeleteFunc(slices.Clone(members), func(member string) bool { return member == actorID })

		if _, err := service.removeFromFeeds(session, source.SaverIDs, source.CollectionID, others); err != nil {
			return derp.Wrap(err, location, "Removing posts", source.CollectionID)
		}
	}

	return nil
}

// ReconcileCollection removes the posts of accounts that a saved Collection no longer carries from the feeds of
// everyone who saved it.  An account is no longer carried when it left the list, withdrew or never gave its
// consent, or when the owner went private, moved, or was deleted.  It works from what is true now, so it is safe
// to run at any time, any number of times, from any server: the second run finds nothing.  A failure to read the
// members is returned and removes nothing, so a fault is never taken for an empty list.
func (service *SavedCollection) ReconcileCollection(session data.Session, collectionID string) (int64, error) {

	const location = "service.SavedCollection.ReconcileCollection"

	collectionID, ok := NormalizeCollectionID(strings.TrimSpace(collectionID))

	if !ok {
		return 0, derp.BadRequest(location, "Invalid Collection", collectionID)
	}

	ownerID, err := primitive.ObjectIDFromHex(collectionID)

	if err != nil {
		return 0, derp.BadRequest(location, "Invalid Collection", collectionID)
	}

	saverIDs, err := service.saversOf(session, collectionID)

	if err != nil {
		return 0, derp.Wrap(err, location, "Reading savers", collectionID)
	}

	if len(saverIDs) == 0 {
		return 0, nil
	}

	actorIDs, err := service.currentMembers(session, ownerID)

	if err != nil {
		return 0, derp.Wrap(err, location, "Reading members", collectionID)
	}

	removed, err := service.removeFromFeeds(session, saverIDs, collectionID, actorIDs)

	if err != nil {
		return removed, derp.Wrap(err, location, "Removing posts", collectionID)
	}

	return removed, nil
}

// RemoveBlockedSavers takes the posts of an owner's saved Collection off the feeds of the Users that the owner's new
// BLOCK rule names.  `matchKey` is the rule's key as Rule-Cleanup carries it, compared with the keys of each
// saver's own actor (model.ActorMatchKeys), the same comparison the rule engine makes, so an ACTOR rule names one
// saver and a DOMAIN rule every saver on that domain.  The reader already leaves a blocked saver out of a read
// (CollectionReader.audiences); this removes what was stored before the block.  The saves themselves stay, as
// they do for every other block.  The owner's savers are the only Users touched, and an owner nobody saved costs
// one indexed read.  It is idempotent.
func (service *SavedCollection) RemoveBlockedSavers(session data.Session, ownerID primitive.ObjectID, matchKey string) (int64, error) {

	const location = "service.SavedCollection.RemoveBlockedSavers"

	if ownerID.IsZero() || (matchKey == "") {
		return 0, nil
	}

	collectionID := ownerID.Hex()
	saverIDs, err := service.saversOf(session, collectionID)

	if err != nil {
		return 0, derp.Wrap(err, location, "Reading savers", collectionID)
	}

	var total int64

	for start := 0; start < len(saverIDs); start += savedCollectionCleanupChunk {

		chunk := saverIDs[start:min(start+savedCollectionCleanupChunk, len(saverIDs))]
		users, err := service.userService.Query(session, exp.In("_id", chunk), option.Fields("_id", "profileUrl"))

		if err != nil {
			return total, derp.Wrap(err, location, "Reading savers' accounts", collectionID)
		}

		blocked := make([]primitive.ObjectID, 0, len(users))

		for _, user := range users {
			if slices.Contains(model.ActorMatchKeys(user.ActivityPubURL()), matchKey) {
				blocked = append(blocked, user.UserID)
			}
		}

		removed, err := service.removeFromFeeds(session, blocked, collectionID, nil)
		total += removed

		if err != nil {
			return total, derp.Wrap(err, location, "Removing posts", collectionID)
		}
	}

	return total, nil
}

// reconcileStates is the Index task's self-healing pass.  The states were just read, so their members are not
// read again.  It checks at most collectionReconcileMax Collections, starting where `cycle` says, so successive
// cycles cover them all.  A failure on one Collection is reported and the rest go on: this is repair work, and it
// must not stop the reads it rides with.  It returns how many items were deleted.
func (service *SavedCollection) reconcileStates(session data.Session, states []savedState, cycle int64) int64 {

	if len(states) == 0 {
		return 0
	}

	count := min(len(states), collectionReconcileMax)
	start := int((cycle * collectionReconcileMax) % int64(len(states)))
	var total int64

	for offset := range count {

		state := states[(start+offset)%len(states)]
		removed, err := service.removeFromFeeds(session, state.SaverIDs, state.CollectionID, state.ActorIDs)

		if err != nil {
			derp.Report(derp.Wrap(err, "service.SavedCollection.reconcileStates", "Reconciling Collection", state.CollectionID))
			continue
		}

		total += removed
	}

	if total > 0 {
		log.Info().Int64("removed", total).Msg("Saved Collection reconcile removed posts of accounts no longer featured")
	}

	return total
}
