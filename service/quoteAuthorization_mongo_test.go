package service

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against the local replica set and skip without it.

// quotePostDocument returns a public quote post with the given id, as Grant receives it once loaded
func quotePostDocument(id string) streams.Document {
	return streams.NewDocument(mapof.Any{"id": id, "visibility": "public"})
}

// TestQuoteAuthorization_ConcurrentRequestsMakeOneStamp answers the same QuoteRequest on several servers at once:
// one stamp, every answer names it, and the quote is counted once
func TestQuoteAuthorization_ConcurrentRequestsMakeOneStamp(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.QuoteAuthorization(ctx, database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	stream := model.NewStream()
	stream.URL = "https://local.example/" + stream.StreamID.Hex()
	_, err := database.Collection("Stream").InsertOne(ctx, bson.M{"_id": stream.StreamID, "quoteCount": 0})
	require.NoError(t, err)

	const quoter = "https://remote.example/users/alice"
	const quotePost = quoter + "/statuses/1"

	var lock sync.Mutex
	results := make([]string, 0, 8)
	notifier := &fakeQuoteNotifier{}

	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			// Each writer gets its own session and service, as a second server would
			session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
			service := QuoteAuthorization{outboxService: &Outbox{}, notificationService: notifier}

			authorization, err := service.Grant(session, &user, &stream, quotePostDocument(quotePost), quoter, quotePost+"/quote", model.QuoteKindFEP044f)
			require.NoError(t, err)
			require.NoError(t, service.notifyOnce(session, &user, &authorization, quotePostDocument(quotePost), quotePostDocument(quotePost), &stream))

			lock.Lock()
			results = append(results, authorization.URL(user.ActivityPubURL()))
			lock.Unlock()
		})
	}

	wait.Wait()

	for _, result := range results {
		require.Equal(t, results[0], result, "every answer names the same stamp")
	}

	count, err := database.Collection("QuoteAuthorization").CountDocuments(ctx, bson.M{"streamId": stream.StreamID, "deleteDate": 0})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.Equal(t, 1, notifier.calls, "only one writer sends the notification")

	var stored bson.M
	require.NoError(t, database.Collection("Stream").FindOne(ctx, bson.M{"_id": stream.StreamID}).Decode(&stored))
	require.EqualValues(t, 1, stored["quoteCount"], "the quote is counted once")
}

// TestQuoteAuthorization_RevokeOnce revokes a stamp from two servers at once: one Delete reaches the quoter,
// it names the stamp and nothing the quote or the post says, the count drops once, and a later request mints a
// new stamp at a new URL
func TestQuoteAuthorization_RevokeOnce(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.QuoteAuthorization(ctx, database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	stream := model.NewStream()
	stream.URL = "https://local.example/" + stream.StreamID.Hex()
	_, err := database.Collection("Stream").InsertOne(ctx, bson.M{"_id": stream.StreamID, "quoteCount": 0})
	require.NoError(t, err)

	const quoter = "https://remote.example/users/alice"
	const quotePost = quoter + "/statuses/1"

	grantSession := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	granter := QuoteAuthorization{outboxService: &Outbox{}, host: "https://local.example"}
	first, err := granter.Grant(grantSession, &user, &stream, quotePostDocument(quotePost), quoter, quotePost+"/quote", model.QuoteKindFEP044f)
	require.NoError(t, err)

	var lock sync.Mutex
	deletes := make([]mapof.Any, 0, 1)

	var wait sync.WaitGroup
	for range 4 {
		wait.Go(func() {
			tasks := postcommit.NewTasks()
			session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
			service := QuoteAuthorization{outboxService: &Outbox{}, host: "https://local.example"}

			err := service.Detach(session, user.UserID, first.QuoteAuthorizationID)
			require.True(t, (err == nil) || derp.IsNotFound(err), "a second detach finds nothing to do")

			lock.Lock()
			for _, task := range tasks.Drain() {
				require.Equal(t, sender.OutboxSendToAllRecipients, task.Name)
				deletes = append(deletes, task.Arguments)
			}
			lock.Unlock()
		})
	}

	wait.Wait()

	require.Len(t, deletes, 1, "only the writer that revoked the stamp sends a Delete")
	remove := deletes[0]
	require.Equal(t, vocab.ActivityTypeDelete, remove.GetString("type"))
	require.Equal(t, []string{quoter}, remove["to"])

	object := remove["object"].(mapof.Any)
	require.Equal(t, first.URL(user.ActivityPubURL()), object.GetString("id"))
	require.Equal(t, quotePost, object.GetString(vocab.PropertyInteractingObject), "the quote post is named by id, never embedded")
	require.Equal(t, stream.URL, object.GetString(vocab.PropertyInteractionTarget))

	var stored bson.M
	require.NoError(t, database.Collection("Stream").FindOne(ctx, bson.M{"_id": stream.StreamID}).Decode(&stored))
	require.EqualValues(t, 0, stored["quoteCount"], "the quote is uncounted once")

	// A revoked stamp is gone, and a later request mints a new one
	err = granter.LoadLive(grantSession, user.UserID, first.QuoteAuthorizationID, &model.QuoteAuthorization{})
	require.True(t, derp.IsNotFound(err))

	second, err := granter.Grant(grantSession, &user, &stream, quotePostDocument(quotePost), quoter, quotePost+"/quote2", model.QuoteKindFEP044f)
	require.NoError(t, err)
	require.NotEqual(t, first.QuoteAuthorizationID, second.QuoteAuthorizationID)

	// Another User cannot detach this author's post
	err = granter.Detach(grantSession, primitive.NewObjectID(), second.QuoteAuthorizationID)
	require.True(t, derp.IsNotFound(err))
}
