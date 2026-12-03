package upgrades

import (
	"context"
	"fmt"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// version41BatchSize is how many Users, and how many URLs, one delete names
const version41BatchSize = 100

// Version41 removes from the search index every post (and profile) of a User who does not consent to search
// (`isIndexable` is not TRUE, or the User is deleted).  Until 2026-12-03 Stream.SearchResult indexed
// posts without asking the author, so the index holds rows that FEP-5feb says must not be searchable.
// Rows indexed before then do not name their author, so each User's rows are found by their profile URL
// and the URLs of the live Streams in their outbox (model.StreamIsOutboxContent); a website page they
// wrote keeps its row.  It only deletes, so it is safe to run again.
//
// RULE: Every query here uses an index, a hundred Users at a time.  Upgrades run before index sync,
// so the authorId index is built here first; the Stream query matches `deleteDate: 0`, which is what
// lets it use the partial idx_Stream_AttributedTo.  Without both, each User cost a scan of the whole
// collection, and on a large Domain the migration outran the 10-minute bound on every boot, which
// also kept index sync from ever running.
func Version41(ctx context.Context, session *mongo.Database) error {

	const location = "queries.upgrades.Version41"

	fmt.Println("... Version 41")

	users := session.Collection("User")
	streams := session.Collection("Stream")
	searchResults := session.Collection("SearchResult")

	authorIndex := sync.SearchResultAuthorIndex()
	authorIndex.Options.SetName(sync.SearchResultAuthorIndexName)

	if _, err := searchResults.Indexes().CreateOne(ctx, authorIndex); err != nil {
		return derp.Wrap(err, location, "Creating the authorId index")
	}

	cursor, err := users.Find(ctx,
		bson.M{"$or": bson.A{
			bson.M{"isIndexable": bson.M{"$ne": true}},
			bson.M{"deleteDate": bson.M{"$gt": 0}},
		}},
		options.Find().SetProjection(bson.M{"_id": 1, "profileUrl": 1}),
	)

	if err != nil {
		return derp.Wrap(err, location, "Listing Users who do not consent to search")
	}

	defer cursor.Close(ctx) // nolint:errcheck // Nothing to report from closing a read cursor

	userIDs := make([]primitive.ObjectID, 0, version41BatchSize)
	profileURLs := make([]string, 0, version41BatchSize)

	flush := func() error {

		if len(userIDs) == 0 {
			return nil
		}

		if err := version41DeleteUserRows(ctx, streams, searchResults, userIDs, profileURLs); err != nil {
			return derp.Wrap(err, location, "Removing search results", len(userIDs))
		}

		userIDs = userIDs[:0]
		profileURLs = profileURLs[:0]
		return nil
	}

	for cursor.Next(ctx) {

		var user struct {
			UserID     primitive.ObjectID `bson:"_id"`
			ProfileURL string             `bson:"profileUrl"`
		}

		if err := cursor.Decode(&user); err != nil {
			return derp.Wrap(err, location, "Reading User")
		}

		userIDs = append(userIDs, user.UserID)

		if user.ProfileURL != "" {
			profileURLs = append(profileURLs, user.ProfileURL)
		}

		if len(userIDs) == version41BatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}

	if err := cursor.Err(); err != nil {
		return derp.Wrap(err, location, "Listing Users who do not consent to search")
	}

	return flush()
}

// version41DeleteUserRows removes the search rows of a batch of Users: rows that name them, their
// profile rows, and rows indexed by the URL of a live Stream they wrote
func version41DeleteUserRows(ctx context.Context, streams *mongo.Collection, searchResults *mongo.Collection, userIDs []primitive.ObjectID, profileURLs []string) error {

	// Rows that name the author (idx_SearchResult_Author)
	if _, err := searchResults.DeleteMany(ctx, bson.M{"authorId": bson.M{"$in": userIDs}}); err != nil {
		return err
	}

	// The authors' own profile rows (idx_SearchResult_URL)
	if len(profileURLs) > 0 {
		if _, err := searchResults.DeleteMany(ctx, bson.M{"url": bson.M{"$in": profileURLs}}); err != nil {
			return err
		}
	}

	// Rows indexed by the URL of a post the authors wrote (idx_Stream_AttributedTo, then
	// idx_SearchResult_URL).  Only their own posts are held to their consent, never a website page
	// they wrote (model.StreamIsOutboxContent), so the rule is applied to each Stream here.
	projection := bson.M{}
	for _, field := range model.StreamOutboxContentFields() {
		projection[field] = 1
	}

	cursor, err := streams.Find(ctx,
		bson.M{"attributedTo.userId": bson.M{"$in": userIDs}, "deleteDate": 0},
		options.Find().SetProjection(projection),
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

		stream := model.NewStream()

		if err := cursor.Decode(&stream); err != nil {
			return err
		}

		if (stream.URL == "") || !model.StreamIsOutboxContent(&stream) {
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
