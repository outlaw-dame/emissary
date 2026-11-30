package upgrades

import (
	"context"
	"fmt"

	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Version38 backfills a PrivilegePeriod for every purchased Privilege that existed before periods
// were recorded, so that "yours to keep" covers subscriptions that began earlier.  An active
// purchase gets an open period from its createDate; a lapsed one still in the database (deleted
// within the last 30 days, before the recycle purges it) gets a closed period ending at its
// deleteDate.  Lapsed purchases already recycled cannot be recovered.  Safe to run again: an open
// period is matched on privilegeId, and a closed one on privilegeId and its exact dates.
func Version38(ctx context.Context, session *mongo.Database) error {

	const location = "queries.upgrades.Version38"

	fmt.Println("... Version 38")

	privileges := session.Collection("Privilege")
	periods := session.Collection("PrivilegePeriod")

	// Only purchases are kept; a Circle membership granted by hand records no period
	cursor, err := privileges.Find(ctx, bson.M{"remotePurchaseId": bson.M{"$exists": true, "$ne": ""}})

	if err != nil {
		return derp.Wrap(err, location, "Querying purchased Privileges")
	}

	defer func() { _ = cursor.Close(ctx) }()

	for cursor.Next(ctx) {

		var privilege struct {
			PrivilegeID     primitive.ObjectID `bson:"_id"`
			UserID          primitive.ObjectID `bson:"userId"`
			IdentityID      primitive.ObjectID `bson:"identityId"`
			CircleID        primitive.ObjectID `bson:"circleId"`
			ProductID       primitive.ObjectID `bson:"productId"`
			IdentifierType  string             `bson:"identifierType"`
			IdentifierValue string             `bson:"identifierValue"`
			CreateDate      int64              `bson:"createDate"`
			DeleteDate      int64              `bson:"deleteDate"`
		}

		if err := cursor.Decode(&privilege); err != nil {
			return derp.Wrap(err, location, "Decoding Privilege")
		}

		grants := bson.A{}

		if !privilege.CircleID.IsZero() {
			grants = append(grants, privilege.CircleID)
		}

		if !privilege.ProductID.IsZero() {
			grants = append(grants, privilege.ProductID)
		}

		// RULE: A period that grants nothing keeps nothing
		if len(grants) == 0 {
			continue
		}

		var filter bson.M

		if privilege.DeleteDate > 0 {
			filter = bson.M{"privilegeId": privilege.PrivilegeID, "startDate": privilege.CreateDate, "endDate": privilege.DeleteDate}
		} else {
			filter = bson.M{"privilegeId": privilege.PrivilegeID, "endDate": int64(0)}
		}

		update := bson.M{
			"$setOnInsert": bson.M{
				"_id":             primitive.NewObjectID(),
				"userId":          privilege.UserID,
				"identityId":      privilege.IdentityID,
				"identifierType":  privilege.IdentifierType,
				"identifierValue": privilege.IdentifierValue,
				"startDate":       privilege.CreateDate,
			},
			"$addToSet": bson.M{"grants": bson.M{"$each": grants}},
		}

		if _, err := periods.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true)); err != nil {
			return derp.Wrap(err, location, "Backfilling privilege period", privilege.PrivilegeID)
		}
	}

	if err := cursor.Err(); err != nil {
		return derp.Wrap(err, location, "Reading purchased Privileges")
	}

	return nil
}
