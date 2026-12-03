package upgrades

import (
	"context"
	"fmt"
	"testing"

	"github.com/EmissarySocial/emissary/queries/sync"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// TestVersion41_RemovesNonConsentingAuthors runs the migration twice: every row of a User whose
// isIndexable is not TRUE, or who is deleted, goes (named by authorId, their profile, or one of their
// live outbox posts' URLs), a website page they wrote keeps its row, and a consenting User's rows and a
// remote row stay
func TestVersion41_RemovesNonConsentingAuthors(t *testing.T) {

	database := newUpgradeTestDatabase(t)
	ctx := context.Background()

	refusing, unset, consenting, deleted := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	_, err := database.Collection("User").InsertMany(ctx, []any{
		bson.M{"_id": refusing, "isIndexable": false, "profileUrl": "https://example.com/@refusing", "deleteDate": 0},
		bson.M{"_id": unset, "profileUrl": "https://example.com/@unset", "deleteDate": 0},
		bson.M{"_id": consenting, "isIndexable": true, "profileUrl": "https://example.com/@consenting", "deleteDate": 0},
		bson.M{"_id": deleted, "isIndexable": true, "profileUrl": "https://example.com/@deleted", "deleteDate": 1},
	})
	require.NoError(t, err)

	// Stored as the Stream service stores them, with a deleteDate.  Outbox posts in each shape on disk
	// (SetLocationOutbox, a Qwerty Article nested in a collection, the Mastodon API), and a website page
	// the refusing User wrote, which keeps its row.
	collection, page := primitive.NewObjectID(), primitive.NewObjectID()

	_, err = database.Collection("Stream").InsertMany(ctx, []any{
		bson.M{"url": "https://example.com/refusing-post", "navigationId": "profile", "parentId": refusing, "parentIds": bson.A{}, "attributedTo": bson.M{"userId": refusing}, "deleteDate": 0},
		bson.M{"url": "https://example.com/refusing-article", "navigationId": "profile", "parentId": collection, "parentIds": bson.A{collection}, "attributedTo": bson.M{"userId": refusing}, "deleteDate": 0},
		bson.M{"url": "https://example.com/refusing-status", "parentId": refusing, "attributedTo": bson.M{"userId": refusing}, "deleteDate": 0},
		bson.M{"_id": page, "url": "https://example.com/refusing-page", "navigationId": page.Hex(), "parentIds": bson.A{}, "attributedTo": bson.M{"userId": refusing}, "deleteDate": 0},
		bson.M{"url": "https://example.com/unset-post", "navigationId": "profile", "parentId": unset, "attributedTo": bson.M{"userId": unset}, "deleteDate": 0},
		bson.M{"url": "https://example.com/consenting-post", "navigationId": "profile", "parentId": consenting, "attributedTo": bson.M{"userId": consenting}, "deleteDate": 0},
	})
	require.NoError(t, err)

	_, err = database.Collection("SearchResult").InsertMany(ctx, []any{
		bson.M{"url": "https://example.com/refusing-post"},
		bson.M{"url": "https://example.com/refusing-article"},
		bson.M{"url": "https://example.com/refusing-status"},
		bson.M{"url": "https://example.com/refusing-page"},
		bson.M{"url": "https://example.com/refusing-new", "authorId": refusing},
		bson.M{"url": "https://example.com/@refusing"},
		bson.M{"url": "https://example.com/unset-post"},
		bson.M{"url": "https://example.com/@deleted"},
		bson.M{"url": "https://example.com/consenting-post"},
		bson.M{"url": "https://example.com/consenting-new", "authorId": consenting},
		bson.M{"url": "https://example.com/@consenting"},
		bson.M{"url": "https://remote.example/post"},
	})
	require.NoError(t, err)

	for run := 0; run < 2; run++ {
		require.NoError(t, Version41(ctx, database))
	}

	require.ElementsMatch(t, []string{
		"https://example.com/refusing-page",
		"https://example.com/consenting-post",
		"https://example.com/consenting-new",
		"https://example.com/@consenting",
		"https://remote.example/post",
	}, version41URLs(t, database.Collection("SearchResult")))

	// The authorId index exists before index sync runs, under the name index sync looks for
	cursor, err := database.Collection("SearchResult").Indexes().List(ctx)
	require.NoError(t, err)

	var specs []bson.M
	require.NoError(t, cursor.All(ctx, &specs))

	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		names = append(names, spec["name"].(string))
	}

	require.Contains(t, names, sync.SearchResultAuthorIndexName)
}

// TestVersion41_Batches removes the rows of more Users, and more Streams, than one batch holds
func TestVersion41_Batches(t *testing.T) {

	database := newUpgradeTestDatabase(t)
	ctx := context.Background()

	count := (version41BatchSize * 2) + 7
	author := primitive.NewObjectID()

	users := []any{bson.M{"_id": author, "isIndexable": false, "deleteDate": 0}}
	streams := make([]any, 0, count)
	rows := make([]any, 0, count*2)

	for index := range count {
		profileURL := fmt.Sprintf("https://example.com/@%d", index)
		postURL := fmt.Sprintf("https://example.com/post-%d", index)
		users = append(users, bson.M{"_id": primitive.NewObjectID(), "profileUrl": profileURL, "deleteDate": 0})
		streams = append(streams, bson.M{"url": postURL, "navigationId": "profile", "parentId": author, "attributedTo": bson.M{"userId": author}, "deleteDate": 0})
		rows = append(rows, bson.M{"url": profileURL}, bson.M{"url": postURL})
	}

	_, err := database.Collection("User").InsertMany(ctx, users)
	require.NoError(t, err)

	_, err = database.Collection("Stream").InsertMany(ctx, streams)
	require.NoError(t, err)

	_, err = database.Collection("SearchResult").InsertMany(ctx, rows)
	require.NoError(t, err)

	require.NoError(t, Version41(ctx, database))
	require.Empty(t, version41URLs(t, database.Collection("SearchResult")))
}

// version41URLs lists the URL of every row in a collection
func version41URLs(t *testing.T, collection *mongo.Collection) []string {

	cursor, err := collection.Find(context.Background(), bson.M{})
	require.NoError(t, err)

	var rows []bson.M
	require.NoError(t, cursor.All(context.Background(), &rows))

	urls := make([]string, 0, len(rows))
	for _, row := range rows {
		urls = append(urls, row["url"].(string))
	}

	return urls
}
