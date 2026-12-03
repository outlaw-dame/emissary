package upgrades

import (
	"context"
	"fmt"

	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// Version42 turns on the QUOTE notification channel ("Quotes of my posts") for every User who already chose
// their channels, so a quote of their post reaches people who signed up before the channel existed, as
// Version40 did for POLL.  A User whose list is empty turned everything off on purpose, and is left alone; a
// User with no list at all reads the defaults, which already include it.  $addToSet makes it safe to run again.
func Version42(ctx context.Context, session *mongo.Database) error {

	const location = "queries.upgrades.Version42"

	fmt.Println("... Version 42")

	filter := bson.M{"notificationChannels.0": bson.M{"$exists": true}}
	update := bson.M{"$addToSet": bson.M{"notificationChannels": "QUOTE"}}

	if _, err := session.Collection("User").UpdateMany(ctx, filter, update); err != nil {
		return derp.Wrap(err, location, "Adding the QUOTE notification channel")
	}

	return nil
}
