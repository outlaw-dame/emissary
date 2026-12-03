package upgrades

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestVersion41_RemovesNonConsentingAuthors runs the migration twice: every row of a User whose
// isIndexable is not TRUE goes (named by authorId, their profile, or one of their Streams' URLs), and
// a consenting User's rows and a remote row stay
func TestVersion41_RemovesNonConsentingAuthors(t *testing.T) {

	database := newUpgradeTestDatabase(t)
	ctx := context.Background()

	refusing, unset, consenting := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	_, err := database.Collection("User").InsertMany(ctx, []any{
		bson.M{"_id": refusing, "isIndexable": false, "profileUrl": "https://example.com/@refusing"},
		bson.M{"_id": unset, "profileUrl": "https://example.com/@unset"},
		bson.M{"_id": consenting, "isIndexable": true, "profileUrl": "https://example.com/@consenting"},
	})
	require.NoError(t, err)

	_, err = database.Collection("Stream").InsertMany(ctx, []any{
		bson.M{"url": "https://example.com/refusing-post", "attributedTo": bson.M{"userId": refusing}},
		bson.M{"url": "https://example.com/unset-post", "attributedTo": bson.M{"userId": unset}},
		bson.M{"url": "https://example.com/consenting-post", "attributedTo": bson.M{"userId": consenting}},
	})
	require.NoError(t, err)

	_, err = database.Collection("SearchResult").InsertMany(ctx, []any{
		bson.M{"url": "https://example.com/refusing-post"},
		bson.M{"url": "https://example.com/refusing-new", "authorId": refusing},
		bson.M{"url": "https://example.com/@refusing"},
		bson.M{"url": "https://example.com/unset-post"},
		bson.M{"url": "https://example.com/consenting-post"},
		bson.M{"url": "https://example.com/@consenting"},
		bson.M{"url": "https://remote.example/post"},
	})
	require.NoError(t, err)

	for run := 0; run < 2; run++ {
		require.NoError(t, Version41(ctx, database))
	}

	cursor, err := database.Collection("SearchResult").Find(ctx, bson.M{})
	require.NoError(t, err)

	var rows []bson.M
	require.NoError(t, cursor.All(ctx, &rows))

	urls := make([]string, 0, len(rows))
	for _, row := range rows {
		urls = append(urls, row["url"].(string))
	}

	require.ElementsMatch(t, []string{
		"https://example.com/consenting-post",
		"https://example.com/@consenting",
		"https://remote.example/post",
	}, urls)
}
