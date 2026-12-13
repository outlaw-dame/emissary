package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestCollectionReader_SwitchEditedInTheDatabase checks what an operator sees after editing the switch with a plain
// update on the Domain document, the way the docs describe: no form, no API, and no restart.  A running server holds
// the Domain in memory, and queries.WatchDomain refreshes it from the change stream, so the reader notices the edit
// on its own.
func TestCollectionReader_SwitchEditedInTheDatabase(t *testing.T) {

	database := newDomainTestDatabase(t)
	server := mongodb.NewServer(database)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	session, err := server.Session(ctx)
	require.NoError(t, err)

	// A running server: its Domain service, its watcher, and a reader that reads the switch through the cache
	domainService := NewDomain()
	populated := newPopulatedDomain("example.com")
	require.NoError(t, domainService.Save(session, &populated, "test"))

	go queries.WatchDomain(ctx, server, domainService.publish)

	reader := NewCollectionReader()
	reader.settings = func() model.SavedCollectionReaderSettings {
		return reader.domainSettings(domainService.Cached())
	}

	require.True(t, reader.Enabled(), "on by default")

	// The edit is made outside the service, like `db.Domain.updateOne({}, {$set: {...}})`
	edit := func(value string) {
		result, err := database.Collection("Domain").UpdateOne(ctx,
			bson.M{"_id": primitive.NilObjectID},
			bson.M{"$set": bson.M{"data." + model.DomainDataSavedCollectionReader: value}},
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), result.MatchedCount, "the Domain document is the one with the zero _id")
	}

	started := time.Now()
	edit("off")
	require.Eventually(t, func() bool { return !reader.Enabled() }, 10*time.Second, 10*time.Millisecond, "off reaches the running reader")
	t.Logf("switch off seen after %s", time.Since(started))

	edit("on")
	require.Eventually(t, reader.Enabled, 10*time.Second, 10*time.Millisecond, "on reaches the running reader")
}
