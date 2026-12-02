package upgrades

import (
	"context"
	"fmt"

	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// Version39 turns on the RECOMMEND notification channel for every User who already chose their
// channels, so a recommendation reaches people who signed up before the channel existed.  A User
// whose list is empty turned everything off on purpose, and is left alone; a User with no list at
// all reads the defaults, which already include it.  $addToSet makes it safe to run again.
func Version39(ctx context.Context, session *mongo.Database) error {

	const location = "queries.upgrades.Version39"

	fmt.Println("... Version 39")

	filter := bson.M{"notificationChannels.0": bson.M{"$exists": true}}
	update := bson.M{"$addToSet": bson.M{"notificationChannels": "RECOMMEND"}}

	if _, err := session.Collection("User").UpdateMany(ctx, filter, update); err != nil {
		return derp.Wrap(err, location, "Adding the RECOMMEND notification channel")
	}

	return nil
}
