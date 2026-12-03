package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ConsentingToSearch returns the subset of the provided local Users who consent, now, to their posts
// being offered to search (`isIndexable`, FEP-5feb).  It reads them in one query, so a caller checks
// a whole page of results at once.  A User who is missing or deleted is not in the result.
func (service *User) ConsentingToSearch(session data.Session, userIDs []primitive.ObjectID) (map[primitive.ObjectID]bool, error) {

	const location = "service.User.ConsentingToSearch"

	result := make(map[primitive.ObjectID]bool, len(userIDs))
	wanted := uniqueNonZeroIDs(userIDs)

	if len(wanted) == 0 {
		return result, nil
	}

	criteria := exp.In("_id", wanted).AndEqual("isIndexable", true)
	users, err := service.Query(session, criteria, option.Fields("_id", "isIndexable"))

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying Users", len(wanted))
	}

	for index := range users {
		if model.UserConsentsToSearch(&users[index]) {
			result[users[index].UserID] = true
		}
	}

	return result, nil
}

// storedIsIndexable reads only the stored `isIndexable` of one User.  A User not stored yet reads FALSE.
func (service *User) storedIsIndexable(session data.Session, userID primitive.ObjectID) (bool, error) {

	stored := model.NewUser()

	if err := service.collection(session).Load(exp.Equal("_id", userID), &stored, option.Fields("isIndexable")); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, "service.User.storedIsIndexable", "Loading User", userID)
	}

	return stored.IsIndexable, nil
}

// searchConsentChanged reports whether a save turns a User's search consent off, which is when their
// rows must leave the search index.  A new User has no rows yet.
func searchConsentChanged(isNew bool, storedIndexable bool, user *model.User) bool {
	return !isNew && storedIndexable && !user.IsIndexable
}

// uniqueNonZeroIDs drops zero and repeated IDs, keeping the first occurrence of each
func uniqueNonZeroIDs(ids []primitive.ObjectID) []primitive.ObjectID {

	seen := make(map[primitive.ObjectID]bool, len(ids))
	result := make([]primitive.ObjectID, 0, len(ids))

	for _, id := range ids {

		if id.IsZero() || seen[id] {
			continue
		}

		seen[id] = true
		result = append(result, id)
	}

	return result
}
