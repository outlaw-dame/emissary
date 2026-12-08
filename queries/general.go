package queries

import (
	"context"

	"github.com/benpate/data"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson"
)

// RawUpdate applies a raw MongoDB update to every record matching the provided criteria
func RawUpdate(ctx context.Context, collection data.Collection, criteria exp.Expression, update bson.M) error {
	_, err := RawUpdateCount(ctx, collection, criteria, update)
	return err
}

// RawUpdateCount applies a raw MongoDB update to every record matching the provided criteria, and returns
// how many records it actually changed.  A record that already holds the new values matches but is not
// counted, so a zero means the update was a no-op.
func RawUpdateCount(ctx context.Context, collection data.Collection, criteria exp.Expression, update bson.M) (int64, error) {

	// Guarantee that we're using MongoDB
	mongo := mongoCollection(collection)

	if mongo == nil {
		return 0, derp.Internal("queries.RawUpdate", "Collection is not a MongoDB collection")
	}

	// Update the database
	result, err := mongo.UpdateMany(ctx, mongodb.ExpressionToBSON(criteria), update)

	if err != nil {
		return 0, derp.Wrap(err, "queries.RawUpdate", "Updating records", criteria, update)
	}

	return result.ModifiedCount, nil
}
