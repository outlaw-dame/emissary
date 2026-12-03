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

// version41BatchSize is how many URLs one delete names
const version41BatchSize = 100

// Version41 removes from the search index every row written by a User who does not consent to search
// (`isIndexable` is not TRUE).  Until 2026-12-03 Stream.SearchResult indexed posts without asking the
// author, so the index holds rows that FEP-5feb says must not be searchable.  Rows indexed before then
// do not name their author, so each User's rows are found by their profile URL and the URLs of the
// Streams they wrote.  It only deletes, so it is safe to run again.
func Version41(ctx context.Context, session *mongo.Database) error {

	const location = "queries.upgrades.Version41"

	fmt.Println("... Version 41")

	users := session.Collection("User")
	streams := session.Collection("Stream")
	searchResults := session.Collection("SearchResult")

	cursor, err := users.Find(ctx,
		bson.M{"isIndexable": bson.M{"$ne": true}},
		options.Find().SetProjection(bson.M{"_id": 1, "profileUrl": 1}),
	)

	if err != nil {
		return derp.Wrap(err, location, "Listing Users who do not consent to search")
	}

	defer cursor.Close(ctx) // nolint:errcheck // Nothing to report from closing a read cursor

	for cursor.Next(ctx) {

		var user struct {
			UserID     primitive.ObjectID `bson:"_id"`
			ProfileURL string             `bson:"profileUrl"`
		}

		if err := cursor.Decode(&user); err != nil {
			return derp.Wrap(err, location, "Reading User")
		}

		// Rows that name the author, and the author's own profile row
		filter := bson.M{"authorId": user.UserID}

		if user.ProfileURL != "" {
			filter = bson.M{"$or": bson.A{filter, bson.M{"url": user.ProfileURL}}}
		}

		if _, err := searchResults.DeleteMany(ctx, filter); err != nil {
			return derp.Wrap(err, location, "Removing search results", user.UserID)
		}

		// Rows indexed by the URL of a Stream the User wrote
		if err := version41DeleteStreamRows(ctx, streams, searchResults, user.UserID); err != nil {
			return derp.Wrap(err, location, "Removing search results for Streams", user.UserID)
		}
	}

	if err := cursor.Err(); err != nil {
		return derp.Wrap(err, location, "Listing Users who do not consent to search")
	}

	return nil
}

// version41DeleteStreamRows removes the search rows for every Stream one User wrote, in batches
func version41DeleteStreamRows(ctx context.Context, streams *mongo.Collection, searchResults *mongo.Collection, userID primitive.ObjectID) error {

	cursor, err := streams.Find(ctx,
		bson.M{"attributedTo.userId": userID},
		options.Find().SetProjection(bson.M{"url": 1}),
	)

	if err != nil {
		return err
	}

	defer cursor.Close(ctx) // nolint:errcheck // Nothing to report from closing a read cursor

	urls := make([]string, 0, version41BatchSize)

	flush := func() error {

		if len(urls) == 0 {
			return nil
		}

		_, err := searchResults.DeleteMany(ctx, bson.M{"url": bson.M{"$in": urls}})
		urls = urls[:0]
		return err
	}

	for cursor.Next(ctx) {

		var stream struct {
			URL string `bson:"url"`
		}

		if err := cursor.Decode(&stream); err != nil {
			return err
		}

		if stream.URL == "" {
			continue
		}

		urls = append(urls, stream.URL)

		if len(urls) == version41BatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}

	if err := cursor.Err(); err != nil {
		return err
	}

	return flush()
}
