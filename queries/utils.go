package queries

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/benpate/data"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// pipeline executes a mongodb pipeline and populates the results into "result"
func pipeline(ctx context.Context, collection data.Collection, result any, pipeline bson.A, opts ...*options.AggregateOptions) error {

	const location = "queries.pipeline"

	// Guarantee that we're using MongoDB
	mongo := mongoCollection(collection)

	if mongo == nil {
		return derp.Internal("queries.pipeline", "Database must be MongoDB")
	}

	// Define a cursor for the pipeline results
	cursor, err := mongo.Aggregate(ctx, pipeline, opts...)

	if err != nil {
		return derp.Wrap(err, location, "Querying database")
	}

	// Execute the query.  Results returned in "result" pointer
	if err := cursor.All(ctx, result); err != nil {
		return derp.Wrap(err, location, "Reading results")
	}

	// Success!
	return nil
}

// mongoCollection Unwraps a data.Collection as the underlying data-mongo.Collection.
// This method is unsafe, but it *should never* fail, unless we're mid-way
// through migrating to another database.
func mongoCollection(original data.Collection) *mongo.Collection {

	switch orig := original.(type) {

	case mongodb.Collection:
		return orig.Mongo()

	case *mongodb.Collection:
		return orig.Mongo()

	default:
		return nil
	}
}

// timeoutContext returns a background context that cancels itself after the provided number of seconds
func timeoutContext(seconds int) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
}

// hasDocument returns TRUE when at least one document matches the filter.  It reads at most one row and only its id.
// A non-empty hint names the index to read through.  If the database says that index does not exist (a server that
// has not finished syncing its indexes), the read is repeated without the hint so the answer is still right.
func hasDocument(ctx context.Context, collection *mongo.Collection, filter bson.M, hint string) (bool, error) {

	opts := options.FindOne().SetProjection(bson.M{"_id": 1})

	if hint != "" {
		opts.SetHint(hint)
	}

	err := collection.FindOne(ctx, filter, opts).Err()

	if (hint != "") && isMissingHint(err) {
		err = collection.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	}

	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return true, nil
}

// isMissingHint returns TRUE when MongoDB refused a query because the hinted index does not exist (BadValue)
func isMissingHint(err error) bool {

	var commandError mongo.CommandError

	return errors.As(err, &commandError) && (commandError.Code == 2) && strings.Contains(commandError.Message, "hint")
}
