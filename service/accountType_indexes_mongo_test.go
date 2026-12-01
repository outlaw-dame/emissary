package service

import (
	"context"
	"testing"

	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// TestPublicationIndexes_Build creates the indexes the Newsfeed's segments rely on, so a typo in a key or an
// option fails here and not at startup on a live server
func TestPublicationIndexes_Build(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, indexsync.Following(ctx, database))
	require.NoError(t, indexsync.Privilege(ctx, database))

	names := func(collection string) map[string]bool {
		cursor, err := database.Collection(collection).Indexes().List(ctx)
		require.NoError(t, err)
		result := map[string]bool{}
		for cursor.Next(ctx) {
			var index bson.M
			require.NoError(t, cursor.Decode(&index))
			result[index["name"].(string)] = true
		}
		return result
	}

	following := names("Following")
	for _, name := range []string{"idx_Following_User_AccountType", "idx_Following_User_Relation", "idx_Following_User_HasArticles"} {
		require.True(t, following[name], name)
	}

	require.True(t, names("Privilege")["idx_Privilege_Identifier_CI"])
}
