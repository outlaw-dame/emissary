package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests need no database.  The rules that need one (the idempotent stamp, the conditional updates on a
// Recommends row) are in featureAuthorization_mongo_test.go, which skips without the local replica set.

// featureTestSession is a session with no database that spools post-commit tasks, so a test can read what a call
// would have sent
type featureTestSession struct {
	tasks *postcommit.Tasks
}

func newFeatureTestSession() featureTestSession {
	return featureTestSession{tasks: postcommit.NewTasks()}
}

func (s featureTestSession) Collection(_ string) data.Collection { return nil }
func (s featureTestSession) Context() context.Context {
	return postcommit.WithContext(context.Background(), s.tasks)
}
func (s featureTestSession) Close() {}

// featureTestActors is an actorLoader that serves fixed actor documents
type featureTestActors map[string]mapof.Any

func (actors featureTestActors) GetActor(actorID string) (streams.Document, error) {
	if actor, exists := actors[actorID]; exists {
		return streams.NewDocument(actor), nil
	}
	return streams.NilDocument(), derp.NotFound("featureTestActors", "No such actor", actorID)
}

// newFeatureTestUser returns a local User of the provided account type, with an actor on local.example
func newFeatureTestUser(accountType string) model.User {
	user := newRecommendTestUser("u"+primitive.NewObjectID().Hex()[18:], accountType)
	user.ProfileURL = "https://local.example/@" + user.UserID.Hex()
	return user
}

// featureRequestActivity returns a FeatureRequest as a remote server sends it
func featureRequestActivity(actor string, object string, instrument any) streams.Document {
	return streams.NewDocument(mapof.Any{
		"id":         actor + "/featured/23/requests/2",
		"type":       model.ActivityTypeFeatureRequest,
		"actor":      actor,
		"object":     object,
		"instrument": instrument,
	})
}

// TestDecideFeatureRequest pins the whole consent rule for a local User: public, discoverable, and not blocking
// the requester
func TestDecideFeatureRequest(t *testing.T) {

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true
	require.True(t, decideFeatureRequest(&user, false))
	require.False(t, decideFeatureRequest(&user, true), "a blocked requester is refused")

	notDiscoverable := user
	notDiscoverable.IsDiscoverable = false
	require.False(t, decideFeatureRequest(&notDiscoverable, false))

	private := user
	private.IsPublic = false
	require.False(t, decideFeatureRequest(&private, false))

	// RULE: Search indexing is not part of consent.  A User who keeps `isIndexable` off (the default) is still
	// listed on Recommends lists, so they may accept a FeatureRequest and hold a stamp.  Their posts are not read
	// into saved Collections (see model.RecommendationItem.NotReadReason), which is a separate matter.
	for _, indexable := range []bool{false, true} {
		candidate := user
		candidate.IsIndexable = indexable
		require.True(t, decideFeatureRequest(&candidate, false), "isIndexable=%v", indexable)
	}

	// RULE: The answer matches the policy the actor publishes, in every case
	for _, candidate := range []model.User{user, notDiscoverable} {
		published := model.FeaturePolicyOf(streams.NewDocument(map[string]any(candidate.GetJSONLD())))
		require.Equal(t, decideFeatureRequest(&candidate, false), published == model.FeaturePolicyPublic)
	}
}

// TestParseFeatureRequest binds a FeatureRequest to the inbox's User and to the signing actor's origin
func TestParseFeatureRequest(t *testing.T) {

	user := newFeatureTestUser(model.AccountTypeStandard)
	const requester = "https://remote.example/users/alice"

	request, err := parseFeatureRequest(&user, featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/23"))
	require.NoError(t, err)
	require.Equal(t, requester+"/featured/23", request.CollectionID)
	require.Equal(t, requester, request.RequesterActorID)
	require.Equal(t, requester+"/featured/23/requests/2", request.ID)

	// An embedded collection is read by its id, without loading anything
	request, err = parseFeatureRequest(&user, featureRequestActivity(requester, user.ActivityPubURL(), mapof.Any{"id": requester + "/featured/24", "type": "FeaturedCollection"}))
	require.NoError(t, err)
	require.Equal(t, requester+"/featured/24", request.CollectionID)

	// RULE: The collection must be on the signing actor's origin, so nobody obtains a stamp for another
	// server's collection
	_, err = parseFeatureRequest(&user, featureRequestActivity(requester, user.ActivityPubURL(), "https://other.example/users/bob/featured/1"))
	require.True(t, derp.IsForbidden(err), "off-origin instrument: %v", err)

	_, err = parseFeatureRequest(&user, featureRequestActivity(requester, user.ActivityPubURL(), "http://remote.example/users/alice/featured/23"))
	require.True(t, derp.IsForbidden(err), "another scheme is another origin: %v", err)

	_, err = parseFeatureRequest(&user, featureRequestActivity(requester, user.ActivityPubURL(), ""))
	require.True(t, derp.IsForbidden(err), "no instrument: %v", err)

	// RULE: The request must name the User whose inbox received it
	_, err = parseFeatureRequest(&user, featureRequestActivity(requester, "https://local.example/@someoneelse", requester+"/featured/23"))
	require.Error(t, err)

	// RULE: A request with no id cannot be answered
	noID := featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/23")
	noID.SetID("")
	_, err = parseFeatureRequest(&user, noID)
	require.True(t, derp.IsBadRequest(err))
}

// TestReceiveRequest_RejectsWithoutConsent answers a User who is not discoverable with a Reject addressed to the
// requester alone, and writes nothing
func TestReceiveRequest_RejectsWithoutConsent(t *testing.T) {

	user := newFeatureTestUser(model.AccountTypeStandard)
	session := newFeatureTestSession()
	service := FeatureAuthorization{outboxService: &Outbox{}}

	const requester = "https://remote.example/users/alice"
	require.NoError(t, service.ReceiveRequest(session, &user, featureRequestActivity(requester, user.ActivityPubURL(), requester+"/featured/23")))

	tasks := session.tasks.Drain()
	require.Len(t, tasks, 1)
	require.Equal(t, sender.OutboxSendToAllRecipients, tasks[0].Name)

	reject := tasks[0].Arguments
	require.Equal(t, vocab.ActivityTypeReject, reject.GetString("type"))
	require.Equal(t, user.ActivityPubURL(), reject.GetString("actor"))
	require.Equal(t, requester+"/featured/23/requests/2", reject.GetString("object"))
	require.Equal(t, []string{requester}, reject["to"])

	// A request bound to another origin is refused before anything is sent
	err := service.ReceiveRequest(session, &user, featureRequestActivity(requester, user.ActivityPubURL(), "https://other.example/c"))
	require.True(t, derp.IsForbidden(err))
	require.Empty(t, session.tasks.Drain())
}

// TestOutbox_FeatureActivities pins the shapes of the four activities this server sends, each addressed to one
// actor
func TestOutbox_FeatureActivities(t *testing.T) {

	session := newFeatureTestSession()
	outbox := Outbox{}

	const local = "https://local.example/@paper"
	const remote = "https://remote.example/users/bob"
	const collection = local + "/pub/featuredCollections/recommends"
	const requestID = collection + "/requests/1"
	const stamp = "https://local.example/@bob/pub/featureAuthorizations/1"

	outbox.SendFeatureRequest(session, local, requestID, remote, collection)
	outbox.SendFeatureAccept(session, local, requestID, stamp, remote)
	outbox.SendFeatureReject(session, local, requestID, remote)
	outbox.SendFeatureAuthorizationDelete(session, local, mapof.Any{"@context": []any{"x"}, "id": stamp, "type": model.ObjectTypeFeatureAuthorization}, remote)

	tasks := session.tasks.Drain()
	require.Len(t, tasks, 4)

	for _, task := range tasks {
		require.Equal(t, sender.OutboxSendToAllRecipients, task.Name)
		require.Equal(t, []string{remote}, task.Arguments["to"], "addressed to one actor")
		require.Equal(t, local, task.Arguments.GetString("actor"))
		require.Contains(t, task.Arguments["@context"], model.ContextFeaturedCollections)
		require.Contains(t, task.Arguments["@context"], vocab.ContextTypeGoToSocial, "interactingObject and interactionTarget are GoToSocial terms")
	}

	request := tasks[0].Arguments
	require.Equal(t, model.ActivityTypeFeatureRequest, request.GetString("type"))
	require.Equal(t, requestID, request.GetString("id"))
	require.Equal(t, remote, request.GetString("object"))
	require.Equal(t, collection, request.GetString("instrument"))

	accept := tasks[1].Arguments
	require.Equal(t, vocab.ActivityTypeAccept, accept.GetString("type"))
	require.Equal(t, requestID, accept.GetString("object"))
	require.Equal(t, stamp, accept.GetString("result"))

	reject := tasks[2].Arguments
	require.Equal(t, vocab.ActivityTypeReject, reject.GetString("type"))
	require.Equal(t, requestID, reject.GetString("object"))
	require.NotContains(t, reject, "result")

	remove := tasks[3].Arguments
	require.Equal(t, vocab.ActivityTypeDelete, remove.GetString("type"))
	object := remove["object"].(mapof.Any)
	require.Equal(t, stamp, object.GetString("id"), "the stamp is embedded")
	require.NotContains(t, object, "@context")

	// A repeated request is answered with a new Accept naming the same stamp
	outbox.SendFeatureAccept(session, local, requestID+"-again", stamp, remote)
	again := session.tasks.Drain()[0].Arguments
	require.NotEqual(t, accept.GetString("id"), again.GetString("id"))
	require.Equal(t, stamp, again.GetString("result"))
}

// TestFeatureAuthorization_IsServable serves a stamp only while its User still consents, whatever its row says
func TestFeatureAuthorization_IsServable(t *testing.T) {

	service := FeatureAuthorization{host: "https://local.example"}

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.IsDiscoverable = true

	remote := model.FeatureAuthorization{CollectionID: "https://remote.example/users/alice/featured/23"}
	local := model.FeatureAuthorization{CollectionID: "https://local.example/@" + primitive.NewObjectID().Hex() + "/pub/featuredCollections/recommends"}

	require.True(t, service.IsServable(&user, &remote))
	require.True(t, service.IsServable(&user, &local))

	// RULE: A User who stopped consenting serves no stamp, even one a revocation missed
	notDiscoverable := user
	notDiscoverable.IsDiscoverable = false
	require.False(t, service.IsServable(&notDiscoverable, &remote))
	require.False(t, service.IsServable(&notDiscoverable, &local))

	private := user
	private.IsPublic = false
	require.False(t, service.IsServable(&private, &remote))

	// RULE: "Let publications recommend me" governs only this server's Recommends lists
	noRecommend := user
	noRecommend.NoRecommend = true
	require.True(t, service.IsServable(&noRecommend, &remote))
	require.False(t, service.IsServable(&noRecommend, &local))
}

// TestRecommendation_ConsentLocalRefusesBlockedOwner refuses, without granting a stamp, a local account that
// blocked the publication whose list asks for it
func TestRecommendation_ConsentLocalRefusesBlockedOwner(t *testing.T) {

	owner := newFeatureTestUser(model.AccountTypeWriter)
	target := newFeatureTestUser(model.AccountTypeStandard)
	target.IsDiscoverable = true

	block := summaryRule(target.UserID, model.RuleTypeActor, model.RuleActionBlock, owner.ActivityPubURL())
	ruleService, session := newRuleService(&ruleStore{records: []model.RuleSummary{block}})

	service := Recommendation{featureAuthorizationService: &FeatureAuthorization{ruleService: ruleService}}

	row := model.NewRecommendation()
	require.NoError(t, service.consentLocal(session, &owner, &target, &row))
	require.Equal(t, model.FeatureStateRefused, row.FeatureState)
	require.Empty(t, row.FeatureAuthorization)

	// Without the block the same account is granted a stamp (which this store cannot write)
	unblockedRules, session := newRuleService(&ruleStore{})
	service.featureAuthorizationService.ruleService = unblockedRules
	row = model.NewRecommendation()
	require.Error(t, service.consentLocal(session, &owner, &target, &row), "an unblocked account reaches Grant")
	require.NotEqual(t, model.FeatureStateRefused, row.FeatureState)
}

// TestVerifyFeatureAuthorization refuses every authorization FEP-7aa9 says to drop
func TestVerifyFeatureAuthorization(t *testing.T) {

	const actor = "https://remote.example/users/bob"
	const stamp = "https://remote.example/users/bob/stamps/1024"
	const collection = "https://local.example/@paper/pub/featuredCollections/recommends"

	good := func() mapof.Any {
		return mapof.Any{
			"id":                stamp,
			"type":              "FeatureAuthorization",
			"interactingObject": collection,
			"interactionTarget": actor,
		}
	}

	require.NoError(t, verifyFeatureAuthorization(streams.NewDocument(good()), stamp, collection, actor))

	refused := map[string]func(mapof.Any){
		"another collection": func(document mapof.Any) { document["interactingObject"] = collection + "-other" },
		"another actor":      func(document mapof.Any) { document["interactionTarget"] = "https://remote.example/users/eve" },
		"another type":       func(document mapof.Any) { document["type"] = "Note" },
		"another id":         func(document mapof.Any) { document["id"] = stamp + "-other" },
		"no target":          func(document mapof.Any) { delete(document, "interactionTarget") },
	}

	for name, mutate := range refused {
		document := good()
		mutate(document)
		err := verifyFeatureAuthorization(streams.NewDocument(document), stamp, collection, actor)
		require.True(t, derp.IsForbidden(err), "%s: %v", name, err)
	}

	// RULE: The stamp is hosted on the actor's own server, even when it names the right actor
	foreign := good()
	foreign["id"] = "https://evil.example/stamps/1"
	err := verifyFeatureAuthorization(streams.NewDocument(foreign), "https://evil.example/stamps/1", collection, actor)
	require.True(t, derp.IsForbidden(err), "a stamp hosted elsewhere: %v", err)
}

// TestCheckFeatureAccept ignores an Accept signed by anyone but the asked actor, and an answer already recorded
func TestCheckFeatureAccept(t *testing.T) {

	row := model.NewRecommendation()
	row.ActorID = "https://remote.example/users/bob"
	row.FeatureState = model.FeatureStatePending

	const stamp = "https://remote.example/users/bob/stamps/1"

	require.Equal(t, featureAcceptVerify, checkFeatureAccept(row, row.ActorID, stamp))

	// RULE: Only the asked actor may consent
	require.Equal(t, featureAcceptIgnore, checkFeatureAccept(row, "https://remote.example/users/eve", stamp))
	require.Equal(t, featureAcceptIgnore, checkFeatureAccept(row, "", stamp))

	// RULE: The authorization is on the actor's origin
	require.Equal(t, featureAcceptRefuse, checkFeatureAccept(row, row.ActorID, "https://evil.example/stamps/1"))
	require.Equal(t, featureAcceptRefuse, checkFeatureAccept(row, row.ActorID, ""))

	// RULE: A row already answered, or removed, changes nothing
	for _, state := range []string{model.FeatureStateNone, model.FeatureStateAuthorized, model.FeatureStateRefused} {
		decided := row
		decided.FeatureState = state
		require.Equal(t, featureAcceptIgnore, checkFeatureAccept(decided, row.ActorID, stamp), state)
	}

	removed := row
	removed.RemovedDate = 1
	require.Equal(t, featureAcceptIgnore, checkFeatureAccept(removed, row.ActorID, stamp))
}

// TestAskRemote asks only an actor whose policy lets the public feature it, and never one without a policy
func TestAskRemote(t *testing.T) {

	owner := newFeatureTestUser(model.AccountTypeWriter)
	const actorID = "https://remote.example/users/bob"

	policy := func(automaticApproval any) mapof.Any {
		actor := mapof.Any{"id": actorID, "type": "Person"}
		if automaticApproval != nil {
			actor["interactionPolicy"] = mapof.Any{"canFeature": mapof.Any{"automaticApproval": automaticApproval}}
		}
		return actor
	}

	ask := func(actor mapof.Any, profile *model.RemoteProfile) model.Recommendation {
		service := Recommendation{actorLoader: featureTestActors{actorID: actor}}
		row := model.NewRecommendation()
		service.askRemote(&owner, recommendTarget{ActorID: actorID, Remote: profile}, &row)
		return row
	}

	// The public: asked, with a request id under the owner's collection
	row := ask(policy([]any{vocab.NamespaceActivityStreamsPublic}), nil)
	require.Equal(t, model.FeatureStatePending, row.FeatureState)
	require.True(t, IsFeatureRequestID(&owner, row.FeatureRequestID), row.FeatureRequestID)

	// RULE: No policy is missing consent: never asked, never federated
	row = ask(policy(nil), nil)
	require.Equal(t, model.FeatureStateNone, row.FeatureState)
	require.Empty(t, row.FeatureRequestID)

	// Only itself: refused without asking
	row = ask(policy([]any{actorID}), nil)
	require.Equal(t, model.FeatureStateRefused, row.FeatureState)
	require.Empty(t, row.FeatureRequestID)

	// Followers only: not asked
	row = ask(policy([]any{actorID + "/followers"}), nil)
	require.Equal(t, model.FeatureStateNone, row.FeatureState)
	require.Empty(t, row.FeatureRequestID)

	// A stored profile is read first, and the loader is not needed
	yes := true
	row = ask(policy(nil), &model.RemoteProfile{CanFeature: &yes})
	require.Equal(t, model.FeatureStatePending, row.FeatureState)

	// An actor that cannot be read, or a loader that returns another actor, is never asked
	unreadable := Recommendation{actorLoader: featureTestActors{}}
	row = model.NewRecommendation()
	unreadable.askRemote(&owner, recommendTarget{ActorID: actorID}, &row)
	require.Equal(t, model.FeatureStateNone, row.FeatureState)

	impostor := policy([]any{vocab.NamespaceActivityStreamsPublic})
	impostor["id"] = "https://remote.example/users/eve"
	row = ask(impostor, nil)
	require.Equal(t, model.FeatureStateNone, row.FeatureState)
}

// TestFeaturedItems publishes only rows that are visible and authorized
func TestFeaturedItems(t *testing.T) {

	const collection = "https://local.example/@paper/pub/featuredCollections/recommends"

	item := func(state string, stamp string, hidden bool) model.RecommendationItem {
		row := model.NewRecommendation()
		row.ActorID = "https://remote.example/users/" + row.RecommendationID.Hex()
		row.FeatureState = state
		row.FeatureAuthorization = stamp
		row.CreateDate = 1755173571000
		return model.RecommendationItem{Recommendation: row, IsOptedOut: hidden}
	}

	authorized := item(model.FeatureStateAuthorized, "https://remote.example/stamps/1", false)

	rows := []model.RecommendationItem{
		authorized,
		item(model.FeatureStatePending, "", false),
		item(model.FeatureStateNone, "", false),
		item(model.FeatureStateRefused, "", false),
		item(model.FeatureStateAuthorized, "", false),
		item(model.FeatureStateAuthorized, "https://remote.example/stamps/2", true),
	}

	result := featuredItems(collection, rows)
	require.Len(t, result, 1)
	require.Equal(t, authorized.ActorID, result[0].FeaturedObject)
	require.Equal(t, "https://remote.example/stamps/1", result[0].FeatureAuthorization)
	require.Equal(t, collection+"#"+authorized.RecommendationID.Hex(), result[0].ID)
	require.Equal(t, int64(1755173571000), result[0].Published)
}

// TestParseRecommendsCollectionURL recognizes only this server's Recommends collections
func TestParseRecommendsCollectionURL(t *testing.T) {

	ownerID := primitive.NewObjectID()
	const host = "https://local.example"

	userID, ok := parseRecommendsCollectionURL(host, host+"/@"+ownerID.Hex()+"/pub/featuredCollections/recommends")
	require.True(t, ok)
	require.Equal(t, ownerID, userID)

	for _, value := range []string{
		"https://remote.example/@" + ownerID.Hex() + "/pub/featuredCollections/recommends",
		"http://local.example/@" + ownerID.Hex() + "/pub/featuredCollections/recommends",
		host + "/@" + ownerID.Hex() + "/pub/featuredCollections/other",
		host + "/@" + ownerID.Hex() + "/pub/featuredCollections/recommends/requests/1",
		host + "/@" + ownerID.Hex() + "/pub/featuredCollections/recommends?x=1",
		host + "/@notanid/pub/featuredCollections/recommends",
		"",
	} {
		_, ok := parseRecommendsCollectionURL(host, value)
		require.False(t, ok, value)
	}

	_, ok = parseRecommendsCollectionURL("", host+"/@"+ownerID.Hex()+"/pub/featuredCollections/recommends")
	require.False(t, ok)
}

// TestFeatureAuthorization_IsLocalRecommends leaves this server's Recommends lists out of FeaturedIn, and keeps
// every other Collection in it
func TestFeatureAuthorization_IsLocalRecommends(t *testing.T) {

	ownerID := primitive.NewObjectID()
	service := FeatureAuthorization{host: "https://local.example"}

	require.True(t, service.IsLocalRecommends("https://local.example/@"+ownerID.Hex()+"/pub/featuredCollections/recommends"))
	require.False(t, service.IsLocalRecommends("https://remote.example/users/alice/featured/23"))
	require.False(t, service.IsLocalRecommends("https://local.example/@"+ownerID.Hex()+"/pub/featuredCollections/other"))
}

// TestIsFeatureRequestID recognizes the owner's own FeatureRequests by id alone, without loading them
func TestIsFeatureRequestID(t *testing.T) {

	owner := newFeatureTestUser(model.AccountTypeWriter)
	other := newFeatureTestUser(model.AccountTypeWriter)

	require.True(t, IsFeatureRequestID(&owner, owner.ActivityPubFeatureRequestURL("1")))
	require.False(t, IsFeatureRequestID(&owner, other.ActivityPubFeatureRequestURL("1")))
	require.False(t, IsFeatureRequestID(&owner, owner.ActivityPubFeatureRequestURL("")))
	require.False(t, IsFeatureRequestID(&owner, owner.ActivityPubFollowersURL()))
	require.False(t, IsFeatureRequestID(&owner, ""))
}

// TestFeaturedCollections_OnlyPublicationsQuery leaves every non-publication's actor without a query
func TestFeaturedCollections_OnlyPublicationsQuery(t *testing.T) {

	// A Recommendation service with no database would fail any query, so a standard account must not reach one
	service := User{recommendationService: &Recommendation{}}
	user := newFeatureTestUser(model.AccountTypeStandard)
	user.HasFeaturedCollection = true

	require.NoError(t, service.populateFeaturedCollections(nil, &user))
	require.False(t, user.HasFeaturedCollection)

	items, err := (&Recommendation{}).FeaturedItems(nil, &user)
	require.NoError(t, err)
	require.Empty(t, items)
}
