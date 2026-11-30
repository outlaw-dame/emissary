package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

/******************************************
 * Privilege Periods
 *
 * A PrivilegePeriod records when a purchased Privilege was active, so that a
 * former subscriber keeps what was published while they were paying ("yours
 * to keep").  Privileges themselves are soft-deleted when a subscription
 * lapses and recycled 30 days later, so the periods live in their own
 * collection, which is deliberately NOT in service.Factory.Collections() and
 * is therefore never recycled.
 *
 * At most one period per Privilege is open (endDate == 0).  A unique partial
 * index on privilegeId enforces it, so two servers saving the same Privilege
 * at once cannot open two periods: the second upsert fails with a duplicate
 * key and retries as an update of the first.
 ******************************************/

// PrivilegePeriodCollection is the collection that holds every PrivilegePeriod
const PrivilegePeriodCollection = "PrivilegePeriod"

// OpenPrivilegePeriod makes sure the Privilege has an open period, starting at `startDate`
// (Unix epoch, milliseconds), and records its current Identity, identifier, and grants. Safe to
// call on every save: an open period keeps its original start, and its grants only ever grow, so
// removing a Circle from a purchase never takes back what was already kept.
func OpenPrivilegePeriod(ctx context.Context, session data.Session, privilege *model.Privilege, startDate int64) error {

	const location = "queries.OpenPrivilegePeriod"

	collection := mongoCollection(session.Collection(PrivilegePeriodCollection))

	if collection == nil {
		return derp.Internal(location, "Collection must be a MongoDB collection")
	}

	grants := privilege.CompoundIDs()

	update := bson.M{
		"$setOnInsert": bson.M{
			"_id":       primitive.NewObjectID(),
			"userId":    privilege.UserID,
			"startDate": startDate,
		},
		"$set": bson.M{
			"identityId":      privilege.IdentityID,
			"identifierType":  privilege.IdentifierType,
			"identifierValue": privilege.IdentifierValue,
		},
		"$addToSet": bson.M{
			"grants": bson.M{"$each": grants},
		},
	}

	filter := bson.M{"privilegeId": privilege.PrivilegeID, "endDate": int64(0)}

	// RULE: Two servers opening the same period at once collide on the unique index;
	// the loser's retry finds the winner's period and updates it instead
	for attempt := 0; attempt < 2; attempt++ {

		_, err := collection.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

		if err == nil {
			return nil
		}

		if mongo.IsDuplicateKeyError(err) {
			continue
		}

		return derp.Wrap(err, location, "Opening privilege period", privilege.PrivilegeID)
	}

	return derp.Internal(location, "Privilege period could not be opened", privilege.PrivilegeID)
}

// ClosePrivilegePeriod ends the Privilege's open period at `endDate` (Unix epoch, milliseconds).
// A Privilege with no open period is left alone, so closing twice is harmless.
func ClosePrivilegePeriod(ctx context.Context, session data.Session, privilegeID primitive.ObjectID, endDate int64) error {

	const location = "queries.ClosePrivilegePeriod"

	collection := mongoCollection(session.Collection(PrivilegePeriodCollection))

	if collection == nil {
		return derp.Internal(location, "Collection must be a MongoDB collection")
	}

	// RULE: A zero end would leave the period open forever
	if endDate <= 0 {
		return derp.BadRequest(location, "End date must be greater than zero", privilegeID)
	}

	filter := bson.M{"privilegeId": privilegeID, "endDate": int64(0)}
	update := bson.M{"$set": bson.M{"endDate": endDate}}

	if _, err := collection.UpdateMany(ctx, filter, update); err != nil {
		return derp.Wrap(err, location, "Closing privilege period", privilegeID)
	}

	return nil
}

// QueryEndedPrivilegePeriods returns every period that has ended for the provided Identity: those
// recorded against its IdentityID, and those bound to any of its identifiers (a Privilege can be
// bought by email address before an Identity for that address exists).  Open periods are left out,
// because an active Privilege is already in Identity.PrivilegeIDs.
func QueryEndedPrivilegePeriods(ctx context.Context, session data.Session, identity *model.Identity) ([]model.PrivilegePeriod, error) {

	const location = "queries.QueryEndedPrivilegePeriods"

	result := make([]model.PrivilegePeriod, 0)

	if identity == nil {
		return result, nil
	}

	collection := mongoCollection(session.Collection(PrivilegePeriodCollection))

	if collection == nil {
		return result, derp.Internal(location, "Collection must be a MongoDB collection")
	}

	// RULE: Only identifiers that are present take part.  An empty value would match every
	// period whose identifier is blank.
	who := bson.A{}

	if !identity.IdentityID.IsZero() {
		who = append(who, bson.M{"identityId": identity.IdentityID})
	}

	if identity.EmailAddress != "" {
		who = append(who, bson.M{"identifierType": model.IdentifierTypeEmail, "identifierValue": identity.EmailAddress})
	}

	if identity.WebfingerUsername != "" {
		who = append(who, bson.M{"identifierType": model.IdentifierTypeWebfinger, "identifierValue": identity.WebfingerUsername})
	}

	if identity.ActivityPubActor != "" {
		who = append(who, bson.M{"identifierType": model.IdentifierTypeActivityPub, "identifierValue": identity.ActivityPubActor})
	}

	if len(who) == 0 {
		return result, nil
	}

	filter := bson.M{"endDate": bson.M{"$gt": 0}, "$or": who}

	cursor, err := collection.Find(ctx, filter)

	if err != nil {
		return result, derp.Wrap(err, location, "Querying ended privilege periods", identity.IdentityID)
	}

	if err := cursor.All(ctx, &result); err != nil {
		return result, derp.Wrap(err, location, "Reading ended privilege periods", identity.IdentityID)
	}

	return result, nil
}
