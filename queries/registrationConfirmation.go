package queries

import (
	"time"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// ClaimRegistrationConfirmation inserts a unique receipt keyed by the server-issued
// registration transaction ID. Call only within the same write transaction as
// account creation; a failed registration must roll back the claim as well.
func ClaimRegistrationConfirmation(session data.Session, id primitive.ObjectID, now time.Time) error {
	const location = "queries.ClaimRegistrationConfirmation"
	if id.IsZero() {
		return derp.BadRequest(location, "Invalid registration confirmation.")
	}
	collection := mongoCollection(session.Collection("RegistrationConfirmation"))
	if collection == nil {
		return derp.Internal(location, "Registration receipt database unavailable")
	}
	// Retain for longer than the maximum token lifetime, including deletion of the
	// account. No credentials or PII are stored in the receipt.
	_, err := collection.InsertOne(session.Context(), bson.M{"_id": id, "expiresAt": now.Add(48 * time.Hour)})
	if mongo.IsDuplicateKeyError(err) {
		return derp.Conflict(location, "Registration confirmation already used.")
	}
	if err != nil {
		return derp.Wrap(err, location, "Claiming registration confirmation")
	}
	return nil
}
