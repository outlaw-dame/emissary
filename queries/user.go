package queries

import (
	"context"

	"github.com/benpate/data"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// UserSetProfileFingerprint writes a User's new profile fingerprint only while the stored one is still the one
// the caller read, so of two servers refreshing the same actor, one writes it (and federates the Update) and the
// other changes nothing.  It returns TRUE when it wrote.
func UserSetProfileFingerprint(ctx context.Context, collection data.Collection, userID primitive.ObjectID, oldFingerprint string, newFingerprint string) (bool, error) {
	return updateOne(ctx, collection, "queries.UserSetProfileFingerprint",
		bson.M{"_id": userID, "profileFingerprint": oldFingerprint, "deleteDate": 0},
		bson.M{"$set": bson.M{"profileFingerprint": newFingerprint}},
	)
}

// UserSetLanguagesDefault stores the languages derived from a User's device (model.User.LanguagesDefault), but
// only while the User has none stored there and has chosen none (model.User.Languages), so the first server to
// derive them writes them and every other server, racing or later, changes nothing.  It returns TRUE when it
// wrote.  An empty list writes nothing.
func UserSetLanguagesDefault(ctx context.Context, collection data.Collection, userID primitive.ObjectID, languages []string) (bool, error) {

	if len(languages) == 0 {
		return false, nil
	}

	// $in [null, []] matches a field that is missing, null, or an empty list
	empty := bson.M{"$in": bson.A{nil, bson.A{}}}

	return updateOne(ctx, collection, "queries.UserSetLanguagesDefault",
		bson.M{"_id": userID, "deleteDate": 0, "languages": empty, "languagesDefault": empty},
		bson.M{"$set": bson.M{"languagesDefault": languages}},
	)
}

// UserSetReadingPreferences writes only a User's chosen languages and regions (model.User.Languages and
// Regions), each only when it is not nil, so it never overwrites any other field that another request, on this
// server or another, is saving at the same moment.  An empty list removes the field, as User.Save stores one
// (omitempty).  The caller normalizes both lists.
func UserSetReadingPreferences(ctx context.Context, collection data.Collection, userID primitive.ObjectID, languages []string, regions []string) error {

	set := bson.M{}
	unset := bson.M{}

	for name, values := range map[string][]string{"languages": languages, "regions": regions} {

		switch {
		case values == nil:
			continue
		case len(values) == 0:
			unset[name] = ""
		default:
			set[name] = values
		}
	}

	update := bson.M{}

	if len(set) > 0 {
		update["$set"] = set
	}

	if len(unset) > 0 {
		update["$unset"] = unset
	}

	if len(update) == 0 {
		return nil
	}

	_, err := updateOne(ctx, collection, "queries.UserSetReadingPreferences", bson.M{"_id": userID, "deleteDate": 0}, update)
	return err
}
