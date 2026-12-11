package upgrades

import (
	"context"

	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Version43 creates the bounded retention index for single-use registration receipts.
func Version43(ctx context.Context, session *mongo.Database) error {
	_, err := session.Collection("RegistrationConfirmation").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "expiresAt", Value: 1}},
		Options: options.Index().SetName("idx_RegistrationConfirmation_Expiry").SetExpireAfterSeconds(0),
	})
	if err != nil {
		return derp.Wrap(err, "queries.upgrades.Version43", "Creating registration receipt expiry index")
	}
	return nil
}
