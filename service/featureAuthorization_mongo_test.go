package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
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

// TestFeatureAuthorization_ConcurrentRequestsMakeOneStamp answers the same FeatureRequest on several servers at
// once: one stamp, and every answer names it
func TestFeatureAuthorization_ConcurrentRequestsMakeOneStamp(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.FeatureAuthorization(context.Background(), database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true

	const requester = "https://remote.example/users/alice"
	activity := featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/23")

	var lock sync.Mutex
	results := make([]string, 0, 8)
	inserts := 0

	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			// Each writer gets its own session and service, as a second server would
			session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
			service := FeatureAuthorization{outboxService: &Outbox{}, notificationService: nil}

			request, err := parseFeatureRequest(&user, activity)
			require.NoError(t, err)

			authorization, inserted, err := service.Grant(session, &user, request.CollectionID, request.RequesterActorID, request.ID)
			require.NoError(t, err)

			lock.Lock()
			results = append(results, authorization.URL(user.ActivityPubURL()))
			if inserted {
				inserts++
			}
			lock.Unlock()
		})
	}

	wait.Wait()

	for _, result := range results {
		require.Equal(t, results[0], result, "every answer names the same stamp")
	}

	count, err := database.Collection("FeatureAuthorization").CountDocuments(context.Background(), bson.M{"userId": user.UserID, "deleteDate": 0})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.Equal(t, 1, inserts, "only the writer that created the stamp reports it, so only one notification is sent")
}

// TestFeatureAuthorization_RevokeOnce revokes a stamp once, sends one Delete to the requester, and lets a later
// request mint a new stamp at a new URL
func TestFeatureAuthorization_RevokeOnce(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.FeatureAuthorization(context.Background(), database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := FeatureAuthorization{outboxService: &Outbox{}, host: "https://local.example"}

	const requester = "https://remote.example/users/alice"
	first, _, err := service.Grant(session, &user, requester+"/featured/23", requester, requester+"/featured/23/requests/1")
	require.NoError(t, err)

	require.NoError(t, service.RemoveSelf(session, &user, first.FeatureAuthorizationID))

	sent := tasks.Drain()
	require.Len(t, sent, 1)
	require.Equal(t, sender.OutboxSendToAllRecipients, sent[0].Name)
	require.Equal(t, vocab.ActivityTypeDelete, sent[0].Arguments.GetString("type"))
	require.Equal(t, first.URL(user.ActivityPubURL()), sent[0].Arguments["object"].(mapof.Any).GetString("id"))
	require.Equal(t, []string{requester}, sent[0].Arguments["to"])

	// A revoked stamp is gone, and revoking it again is NotFound and sends nothing
	err = service.LoadLive(session, user.UserID, first.FeatureAuthorizationID, &model.FeatureAuthorization{})
	require.True(t, derp.IsNotFound(err))
	require.True(t, derp.IsNotFound(service.RemoveSelf(session, &user, first.FeatureAuthorizationID)))
	require.Empty(t, tasks.Drain())

	// A new request for the same collection mints a new stamp
	second, _, err := service.Grant(session, &user, requester+"/featured/23", requester, requester+"/featured/23/requests/2")
	require.NoError(t, err)
	require.NotEqual(t, first.FeatureAuthorizationID, second.FeatureAuthorizationID)

	// Turning off consent revokes it, with one Delete per stamp
	_, _, err = service.Grant(session, &user, requester+"/featured/24", requester, requester+"/featured/24/requests/1")
	require.NoError(t, err)
	require.NoError(t, service.RevokeAll(session, &user))
	require.Len(t, tasks.Drain(), 2)

	live, err := service.QueryLivePage(session, user.UserID, primitive.NilObjectID, 1000)
	require.NoError(t, err)
	require.Empty(t, live)
}

// TestFeatureAuthorization_StampPerRequester keeps one stamp per requester when two actors on one origin ask for
// the same collection, and sends each stamp's Delete to its own requester.  Keyed by collection alone, the first
// requester (Mallory, asking for Carol's collection) held the only stamp, and Carol was never told it was revoked.
func TestFeatureAuthorization_StampPerRequester(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.FeatureAuthorization(context.Background(), database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := FeatureAuthorization{outboxService: &Outbox{}, host: "https://local.example"}

	const mallory = "https://remote.example/users/mallory"
	const carol = "https://remote.example/users/carol"
	const collection = carol + "/featured/1"

	fromMallory, inserted, err := service.Grant(session, &user, collection, mallory, mallory+"/requests/1")
	require.NoError(t, err)
	require.True(t, inserted)

	fromCarol, inserted, err := service.Grant(session, &user, collection, carol, carol+"/requests/1")
	require.NoError(t, err)
	require.True(t, inserted, "Carol's request gets a stamp of its own")
	require.NotEqual(t, fromMallory.FeatureAuthorizationID, fromCarol.FeatureAuthorizationID)
	require.Equal(t, carol, fromCarol.RequesterActorID)
	require.Equal(t, "https://remote.example", fromCarol.RequesterOrigin)

	require.NoError(t, service.RevokeAll(session, &user))

	recipients := make([]any, 0, 2)
	for _, task := range tasks.Drain() {
		recipients = append(recipients, task.Arguments["to"].([]string)[0])
	}
	require.ElementsMatch(t, []any{mallory, carol}, recipients, "each requester is told about its own stamp")
}

// TestFeatureAuthorization_RevokePagesThroughEveryStamp revokes every live stamp, however many pages they span,
// and RevokeLocal revokes only this server's Recommends lists, however many other stamps come first
func TestFeatureAuthorization_RevokePagesThroughEveryStamp(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.FeatureAuthorization(context.Background(), database))
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := FeatureAuthorization{outboxService: &Outbox{}, recommendationService: newRecommendationTestService(), host: "https://local.example"}

	const requester = "https://remote.example/users/alice"
	total := featureAuthorizationPageSize*2 + 37

	for index := range total {
		_, _, err := service.Grant(session, &user, requester+"/featured/"+primitive.NewObjectID().Hex(), requester, requester+"/requests/"+string(rune('a'+index%26)))
		require.NoError(t, err)
	}

	// Local Recommends stamps, older than a full page of remote ones that RevokeLocal must skip past
	for range featureAuthorizationPageSize + 5 {
		owner := "https://local.example/@" + primitive.NewObjectID().Hex()
		_, _, err := service.Grant(session, &user, owner+"/pub/featuredCollections/recommends", owner, "")
		require.NoError(t, err)
	}

	for range featureAuthorizationPageSize + 5 {
		_, _, err := service.Grant(session, &user, requester+"/featured/"+primitive.NewObjectID().Hex(), requester, "")
		require.NoError(t, err)
	}

	require.NoError(t, service.RevokeLocal(session, &user))
	require.Empty(t, tasks.Drain(), "a local list is changed directly, never through the network")

	featuredIn, hasMore, err := service.QueryFeaturedIn(session, user.UserID, FeaturedInMaxItems)
	require.NoError(t, err)
	require.Len(t, featuredIn, FeaturedInMaxItems)
	require.True(t, hasMore)

	remaining, err := database.Collection("FeatureAuthorization").CountDocuments(context.Background(), bson.M{"userId": user.UserID, "deleteDate": 0})
	require.NoError(t, err)
	require.Equal(t, int64(total+featureAuthorizationPageSize+5), remaining, "every local stamp is revoked, and only those")

	require.NoError(t, service.RevokeAll(session, &user))
	require.Len(t, tasks.Drain(), int(remaining), "one Delete per stamp, past the first page")

	live, err := service.QueryLivePage(session, user.UserID, primitive.NilObjectID, 10)
	require.NoError(t, err)
	require.Empty(t, live)
}

// TestFeatureAuthorization_OriginCap rejects a new stamp for an origin that holds FeatureAuthorizationMaxPerOrigin,
// still answers a repeated request for a stamp it holds, and never notifies for a stamp that already existed
func TestFeatureAuthorization_OriginCap(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.FeatureAuthorization(context.Background(), database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}

	// No notification service: a call that notified would panic
	service := FeatureAuthorization{outboxService: &Outbox{}, host: "https://local.example"}

	const requester = "https://remote.example/users/alice"

	first, _, err := service.Grant(session, &user, requester+"/featured/23", requester, requester+"/featured/23/requests/2")
	require.NoError(t, err)

	// RULE: A repeated request is answered with the same stamp, and notifies nobody
	require.NoError(t, service.ReceiveRequest(session, &user, featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/23")))
	sent := tasks.Drain()
	require.Len(t, sent, 1)
	require.Equal(t, vocab.ActivityTypeAccept, sent[0].Arguments.GetString("type"))
	require.Equal(t, first.URL(user.ActivityPubURL()), sent[0].Arguments.GetString("result"))

	for index := 1; index < FeatureAuthorizationMaxPerOrigin; index++ {
		_, _, err := service.Grant(session, &user, requester+"/featured/"+primitive.NewObjectID().Hex(), "https://remote.example/users/u"+primitive.NewObjectID().Hex(), "")
		require.NoError(t, err)
	}

	// RULE: Past the cap, a new collection is Rejected and no stamp is written
	require.NoError(t, service.ReceiveRequest(session, &user, featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/99")))
	sent = tasks.Drain()
	require.Len(t, sent, 1)
	require.Equal(t, vocab.ActivityTypeReject, sent[0].Arguments.GetString("type"))

	count, err := database.Collection("FeatureAuthorization").CountDocuments(context.Background(), bson.M{"userId": user.UserID, "deleteDate": 0})
	require.NoError(t, err)
	require.Equal(t, int64(FeatureAuthorizationMaxPerOrigin), count)

	// A stamp the origin already holds is still answered with it
	require.NoError(t, service.ReceiveRequest(session, &user, featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/23")))
	sent = tasks.Drain()
	require.Len(t, sent, 1)
	require.Equal(t, vocab.ActivityTypeAccept, sent[0].Arguments.GetString("type"))
	require.Equal(t, first.URL(user.ActivityPubURL()), sent[0].Arguments.GetString("result"))
}

// TestRecommendation_DeleteByUserIDWithdrawsStamps withdraws the stamps local Users gave a deleted publication's
// list, and leaves their other stamps alone
func TestRecommendation_DeleteByUserIDWithdrawsStamps(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.FeatureAuthorization(context.Background(), database))
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	featureService := &FeatureAuthorization{outboxService: &Outbox{}, host: "https://local.example"}
	service := newRecommendationTestService()
	service.featureAuthorizationService = featureService

	owner := newFeatureTestUser(model.AccountTypeWriter)
	other := newFeatureTestUser(model.AccountTypeWriter)
	reader := newFeatureTestUser(model.AccountTypeStandard)

	_, _, err := featureService.Grant(session, &reader, owner.ActivityPubRecommendsCollectionURL(), owner.ActivityPubURL(), "")
	require.NoError(t, err)
	kept, _, err := featureService.Grant(session, &reader, other.ActivityPubRecommendsCollectionURL(), other.ActivityPubURL(), "")
	require.NoError(t, err)

	require.NoError(t, service.DeleteByUserID(session, &owner))

	live, err := featureService.QueryLivePage(session, reader.UserID, primitive.NilObjectID, 10)
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, kept.FeatureAuthorizationID, live[0].FeatureAuthorizationID)
}

// TestRecommendation_FeatureConsent walks a remote row through FEP-7aa9 consent: asked, an Accept signed by
// another actor ignored, the asked actor's Accept verified and recorded, then revoked by its Delete
func TestRecommendation_FeatureConsent(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}

	owner := newFeatureTestUser(model.AccountTypeWriter)
	const actorID = "https://remote.example/users/bob"
	const stamp = "https://remote.example/users/bob/stamps/1024"

	service := newRecommendationTestService()
	service.outboxService = &Outbox{}
	service.actorLoader = featureTestActors{actorID: {
		"id":                actorID,
		"type":              "Person",
		"interactionPolicy": mapof.Any{"canFeature": mapof.Any{"automaticApproval": []any{vocab.NamespaceActivityStreamsPublic}}},
	}}
	service.loadDocument = func(_ primitive.ObjectID, url string) (streams.Document, error) {
		return streams.NewDocument(mapof.Any{
			"id":                url,
			"type":              model.ObjectTypeFeatureAuthorization,
			"interactingObject": owner.ActivityPubRecommendsCollectionURL(),
			"interactionTarget": actorID,
		}), nil
	}

	// A list shows only accounts whose own actor has been read (FetchedDate), so the account needs a stored profile
	_, err := database.Collection("RemoteProfile").InsertOne(context.Background(), bson.M{
		"_id": primitive.NewObjectID(), "actorId": actorID, "canFeature": true, "deleteDate": 0, "fetchedDate": time.Now().Unix(),
	})
	require.NoError(t, err)

	row, err := service.Add(session, &owner, actorID, "")
	require.NoError(t, err)
	require.Equal(t, model.FeatureStatePending, row.FeatureState)

	var request mapof.Any
	for _, task := range tasks.Drain() {
		if task.Arguments.GetString("type") == model.ActivityTypeFeatureRequest {
			request = task.Arguments
		}
	}
	require.NotNil(t, request, "a FeatureRequest is queued")
	require.Equal(t, row.FeatureRequestID, request.GetString("id"))

	accept := func(signer string, result string) streams.Document {
		return streams.NewDocument(mapof.Any{"type": "Accept", "actor": signer, "object": row.FeatureRequestID, "result": result})
	}

	// RULE: An Accept signed by another actor is ignored
	require.NoError(t, service.ReceiveFeatureAccept(session, &owner, accept("https://remote.example/users/eve", stamp)))
	require.Empty(t, tasks.Drain())

	// The asked actor's Accept queues the verification
	require.NoError(t, service.ReceiveFeatureAccept(session, &owner, accept(actorID, stamp)))
	queued := tasks.Drain()
	require.Len(t, queued, 1)
	require.Equal(t, TaskVerifyFeatureAuthorization, queued[0].Name)

	// Verification needs the owner's User record; write the row's state directly as the task would, after
	// checking the shape the task checks
	document, _ := service.loadDocument(owner.UserID, stamp)
	require.NoError(t, verifyFeatureAuthorization(document, stamp, owner.ActivityPubRecommendsCollectionURL(), actorID))

	changed, err := queries.RecommendationSetFeatureAuthorized(session.Context(), service.collection(session), owner.UserID, row.FeatureRequestID, "https://remote.example/users/eve", stamp, 1)
	require.NoError(t, err)
	require.False(t, changed, "the update matches the asked actor only")

	changed, err = queries.RecommendationSetFeatureAuthorized(session.Context(), service.collection(session), owner.UserID, row.FeatureRequestID, actorID, stamp, 1)
	require.NoError(t, err)
	require.True(t, changed)

	items, err := service.FeaturedItems(session, &owner)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, stamp, items[0].FeatureAuthorization)

	// A Reject after the Accept changes nothing
	require.NoError(t, service.ReceiveFeatureReject(session, &owner, streams.NewDocument(mapof.Any{"type": "Reject", "actor": actorID, "object": row.FeatureRequestID})))
	items, err = service.FeaturedItems(session, &owner)
	require.NoError(t, err)
	require.Len(t, items, 1)

	// RULE: Only the account the authorization names may revoke it
	revoke := func(signer string) streams.Document {
		return streams.NewDocument(mapof.Any{"type": "Delete", "actor": signer, "object": mapof.Any{
			"id": stamp, "type": model.ObjectTypeFeatureAuthorization,
			"interactingObject": owner.ActivityPubRecommendsCollectionURL(), "interactionTarget": signer,
		}})
	}

	require.NoError(t, service.ReceiveFeatureRevocation(session, &owner, revoke("https://remote.example/users/eve")))
	items, err = service.FeaturedItems(session, &owner)
	require.NoError(t, err)
	require.Len(t, items, 1)

	isRevocation, err := service.IsFeatureRevocation(session, &owner, streams.NewDocument(mapof.Any{"type": "Delete", "actor": actorID, "object": stamp}))
	require.NoError(t, err)
	require.True(t, isRevocation, "a bare authorization URL a row holds is recognized")

	require.NoError(t, service.ReceiveFeatureRevocation(session, &owner, revoke(actorID)))
	items, err = service.FeaturedItems(session, &owner)
	require.NoError(t, err)
	require.Empty(t, items)

	ownerView, err := service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Len(t, ownerView, 1)
	require.True(t, ownerView[0].IsRemoved(), "a revoked authorization removes the account, as if it removed itself")
	require.Equal(t, model.FeatureStateRefused, ownerView[0].FeatureState)

	// It can never be added again
	_, err = service.Add(session, &owner, actorID, "")
	require.True(t, derp.IsForbidden(err))
}

// TestRecommendation_RejectRefuses records a Reject from the asked actor, and ignores one from anyone else
func TestRecommendation_RejectRefuses(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	owner := newFeatureTestUser(model.AccountTypeWriter)
	const actorID = "https://remote.example/users/bob"

	yes := true
	_, err := database.Collection("RemoteProfile").InsertOne(context.Background(), bson.M{
		"_id": primitive.NewObjectID(), "actorId": actorID, "canFeature": yes, "deleteDate": 0,
	})
	require.NoError(t, err)

	service := newRecommendationTestService()
	service.outboxService = &Outbox{}

	row, err := service.Add(session, &owner, actorID, "")
	require.NoError(t, err)
	require.Equal(t, model.FeatureStatePending, row.FeatureState)

	reject := func(signer string) streams.Document {
		return streams.NewDocument(mapof.Any{"type": "Reject", "actor": signer, "object": row.FeatureRequestID})
	}

	require.NoError(t, service.ReceiveFeatureReject(session, &owner, reject("https://remote.example/users/eve")))
	view, err := service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Equal(t, model.FeatureStatePending, view[0].FeatureState)

	require.NoError(t, service.ReceiveFeatureReject(session, &owner, reject(actorID)))
	view, err = service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Equal(t, model.FeatureStateRefused, view[0].FeatureState)
	require.False(t, view[0].IsRemoved(), "a declined request leaves the row on the Qwerty profile")
}
