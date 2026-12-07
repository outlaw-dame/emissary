package service

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run against the local replica set and skip without it.  The Stream and Notification services are
// replaced by fakes (the quoteStreams and quoteNotifier seams), so each test builds only the collections it reads.

// fakeQuoteStreams serves Streams by URL and ID, and records the shares writes
type fakeQuoteStreams struct {
	lock      sync.Mutex
	streams   map[string]model.Stream
	added     []string
	removed   []string
	removeErr error // Returned by RemoveResponseCollectionItem while set
}

func (fake *fakeQuoteStreams) LoadByURL(_ data.Session, streamURL string, result *model.Stream) error {

	fake.lock.Lock()
	defer fake.lock.Unlock()

	if stream, ok := fake.streams[streamURL]; ok {
		*result = stream
		return nil
	}

	return derp.NotFound("fakeQuoteStreams", "Not found", streamURL)
}

func (fake *fakeQuoteStreams) LoadByID(_ data.Session, streamID primitive.ObjectID, result *model.Stream) error {

	fake.lock.Lock()
	defer fake.lock.Unlock()

	for _, stream := range fake.streams {
		if stream.StreamID == streamID {
			*result = stream
			return nil
		}
	}

	return derp.NotFound("fakeQuoteStreams", "Not found", streamID)
}

func (fake *fakeQuoteStreams) AddResponseCollectionItem(_ data.Session, _ string, _ string, activityURL string) error {
	fake.lock.Lock()
	defer fake.lock.Unlock()
	fake.added = append(fake.added, activityURL)
	return nil
}

func (fake *fakeQuoteStreams) RemoveResponseCollectionItem(_ data.Session, _ string, _ string, activityURL string) error {
	fake.lock.Lock()
	defer fake.lock.Unlock()

	if fake.removeErr != nil {
		return fake.removeErr
	}

	fake.removed = append(fake.removed, activityURL)
	return nil
}

// setPolicy changes the quote policy that LoadByURL and LoadByID report for a Stream
func (fake *fakeQuoteStreams) setPolicy(stream model.Stream, policy string) {
	fake.lock.Lock()
	defer fake.lock.Unlock()
	stream.QuotePolicy = policy
	fake.streams[stream.URL] = stream
}

// fakeQuoteNotifier counts notifications, and fails while `err` is set
type fakeQuoteNotifier struct {
	lock  sync.Mutex
	calls int
	err   error
}

func (fake *fakeQuoteNotifier) NotifyQuote(_ data.Session, _ *model.User, _ streams.Document, _ streams.Document, _ *model.Stream) error {

	fake.lock.Lock()
	defer fake.lock.Unlock()

	if fake.err != nil {
		return fake.err
	}

	fake.calls++
	return nil
}

// quoteTestEnv is one local author with one public, published Stream, and a QuoteAuthorization service wired to
// real Follower, Rule, and QuoteAuthorization collections
type quoteTestEnv struct {
	t        *testing.T
	database *mongo.Database
	ctx      context.Context
	tasks    *postcommit.Tasks
	session  spoolingSession
	service  *QuoteAuthorization
	streams  *fakeQuoteStreams
	notifier *fakeQuoteNotifier
	user     model.User
	stream   model.Stream
}

func newQuoteTestEnv(t *testing.T) *quoteTestEnv {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.QuoteAuthorization(ctx, database))

	user := newFeatureTestUser(model.AccountTypeStandard)
	user.ProfileURL = quoteTestHost + "/@" + user.UserID.Hex()

	stream := model.NewStream()
	stream.URL = quoteTestHost + "/" + stream.StreamID.Hex()
	stream.AttributedTo.UserID = user.UserID
	stream.AttributedTo.ProfileURL = user.ActivityPubURL()
	stream.DefaultAllow = model.NewAnonymousPermissions()
	stream.PublishDate = 1

	_, err := database.Collection("Stream").InsertOne(ctx, bson.M{"_id": stream.StreamID, "quoteCount": 0})
	require.NoError(t, err)

	fakeStreams := &fakeQuoteStreams{streams: map[string]model.Stream{stream.URL: stream}}
	notifier := &fakeQuoteNotifier{}
	tasks := postcommit.NewTasks()

	return &quoteTestEnv{
		t:        t,
		database: database,
		ctx:      ctx,
		tasks:    tasks,
		session:  spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks},
		streams:  fakeStreams,
		notifier: notifier,
		user:     user,
		stream:   stream,
		service: &QuoteAuthorization{
			followerService:     &Follower{},
			ruleService:         &Rule{},
			outboxService:       &Outbox{},
			notificationService: notifier,
			streamService:       fakeStreams,
			host:                quoteTestHost,
		},
	}
}

// quoteCount returns the Stream's stored quoteCount
func (env *quoteTestEnv) quoteCount() int64 {

	var stored bson.M
	require.NoError(env.t, env.database.Collection("Stream").FindOne(env.ctx, bson.M{"_id": env.stream.StreamID}).Decode(&stored))

	switch count := stored["quoteCount"].(type) {
	case int32:
		return int64(count)
	case int64:
		return count
	}

	return -1
}

// stamps returns every stamp (live or revoked) stored for the Stream
func (env *quoteTestEnv) stamps() []model.QuoteAuthorization {

	cursor, err := env.database.Collection("QuoteAuthorization").Find(env.ctx, bson.M{"streamId": env.stream.StreamID})
	require.NoError(env.t, err)

	var result []model.QuoteAuthorization
	require.NoError(env.t, cursor.All(env.ctx, &result))
	return result
}

// stamp returns one stored stamp by ID
func (env *quoteTestEnv) stamp(id primitive.ObjectID) model.QuoteAuthorization {

	var result model.QuoteAuthorization
	require.NoError(env.t, env.database.Collection("QuoteAuthorization").FindOne(env.ctx, bson.M{"_id": id}).Decode(&result))
	return result
}

// follow records that an actor follows the author through ActivityPub
func (env *quoteTestEnv) follow(actorID string) {

	follower := model.NewFollower()
	follower.ParentType = model.FollowerTypeUser
	follower.ParentID = env.user.UserID
	follower.Method = model.FollowerMethodActivityPub
	follower.Actor.ProfileURL = actorID

	_, err := env.database.Collection("Follower").InsertOne(env.ctx, follower)
	require.NoError(env.t, err)
}

// filter adds one of the author's rules against an actor or domain key
func (env *quoteTestEnv) filter(action string, matchKey string) {

	rule := model.NewRule()
	rule.UserID = env.user.UserID
	rule.Action = action
	rule.MatchKey = matchKey

	_, err := env.database.Collection("Rule").InsertOne(env.ctx, rule)
	require.NoError(env.t, err)
}

// grant stores a stamp for a quote, as ProcessRequest would, and counts it
func (env *quoteTestEnv) grant(quoter string, quotePost string, kind string) model.QuoteAuthorization {

	authorization, err := env.service.Grant(env.session, &env.user, &env.stream, quotePostDocument(quotePost), quoter, quotePost+"/request", kind)
	require.NoError(env.t, err)
	return authorization
}

// deleteTasks returns the outbound Delete tasks the session has spooled, and leaves none behind
func (env *quoteTestEnv) deleteTasks() []mapof.Any {

	result := make([]mapof.Any, 0)

	for _, task := range env.tasks.Drain() {
		if task.Name == sender.OutboxSendToAllRecipients {
			result = append(result, task.Arguments)
		}
	}

	return result
}

// TestQuoteAuthorization_Decide reads the author's own records: the policy, the Follower rows, and the rules
func TestQuoteAuthorization_Decide(t *testing.T) {

	env := newQuoteTestEnv(t)

	const stranger = "https://remote.example/users/stranger"
	const friend = "https://remote.example/users/friend"
	const blocked = "https://blocked.example/users/bob"
	const muted = "https://muted.example/users/carol"

	decide := func(actorID string) bool {
		approved, err := env.service.Decide(env.session, &env.stream, actorID)
		require.NoError(t, err)
		return approved
	}

	// Everyone, until the author's rules say otherwise
	require.True(t, decide(stranger))
	require.True(t, decide(env.user.ActivityPubURL()), "an author may always quote their own post")

	env.filter(model.RuleActionBlock, model.ActorMatchKeys(blocked)[1])
	env.filter(model.RuleActionMute, model.ActorMatchKeys(muted)[0])
	require.False(t, decide(blocked), "a blocked domain")
	require.False(t, decide(muted), "a muted actor is not invited to quote")
	require.True(t, decide(stranger))

	// Followers: only an ActivityPub follower of this author, and still not one the rules block
	env.stream.QuotePolicy = model.QuotePolicyFollowers
	require.False(t, decide(stranger))
	env.follow(friend)
	require.True(t, decide(friend))
	require.False(t, decide(stranger), "someone who does not follow this author")
	require.True(t, decide(env.user.ActivityPubURL()))

	env.filter(model.RuleActionBlock, model.ActorMatchKeys(friend)[0])
	require.False(t, decide(friend), "blocking a follower withdraws consent")

	// Nobody, and a Stream that is not published
	env.stream.QuotePolicy = model.QuotePolicyNobody
	require.False(t, decide(stranger))
	env.stream.QuotePolicy = model.QuotePolicyEveryone
	env.stream.UnPublishDate = 1
	require.False(t, decide(stranger), "an unpublished Stream is not quotable")
}

// TestQuoteAuthorization_IsServable serves a stamp only while the author still consents to it
func TestQuoteAuthorization_IsServable(t *testing.T) {

	env := newQuoteTestEnv(t)

	const quoter = "https://remote.example/users/alice"
	authorization := env.grant(quoter, quoter+"/statuses/1", model.QuoteKindFEP044f)

	require.True(t, env.service.IsServable(env.session, &authorization))

	// A stamp that claims another author's Stream is never served
	other := authorization
	other.UserID = primitive.NewObjectID()
	require.False(t, env.service.IsServable(env.session, &other))

	// A dd4b row is consented to by shares, never by a stamp
	dd4b := authorization
	dd4b.Kind = model.QuoteKindFEP_dd4b
	require.False(t, env.service.IsServable(env.session, &dd4b))

	// A Stream that is gone
	missing := authorization
	missing.StreamID = primitive.NewObjectID()
	require.False(t, env.service.IsServable(env.session, &missing))

	// The author closes quoting before a revocation reaches this stamp
	env.streams.setPolicy(env.stream, model.QuotePolicyNobody)
	require.False(t, env.service.IsServable(env.session, &authorization))

	// ...or blocks the quoter
	env.streams.setPolicy(env.stream, model.QuotePolicyEveryone)
	require.True(t, env.service.IsServable(env.session, &authorization))
	env.filter(model.RuleActionBlock, model.ActorMatchKeys(quoter)[0])
	require.False(t, env.service.IsServable(env.session, &authorization))
}

// TestQuoteAuthorization_RevokeUnlessQuotable revokes only the stamps the narrowed policy no longer approves,
// uncounts each once, and sends each quoter its own Delete
func TestQuoteAuthorization_RevokeUnlessQuotable(t *testing.T) {

	env := newQuoteTestEnv(t)

	const friend = "https://remote.example/users/friend"
	const stranger = "https://other.example/users/stranger"

	env.follow(friend)
	keep := env.grant(friend, friend+"/statuses/1", model.QuoteKindFEP044f)
	drop := env.grant(stranger, stranger+"/statuses/1", model.QuoteKindFEP044f)
	require.EqualValues(t, 2, env.quoteCount())

	// Nothing to revoke while the policy approves both
	require.NoError(t, env.service.RevokeUnlessQuotable(env.session, &env.stream))
	require.Empty(t, env.deleteTasks())
	require.EqualValues(t, 2, env.quoteCount())

	env.stream.QuotePolicy = model.QuotePolicyFollowers
	require.NoError(t, env.service.RevokeUnlessQuotable(env.session, &env.stream))

	require.Zero(t, env.stamp(keep.QuoteAuthorizationID).DeleteDate, "a follower's stamp is kept")
	revoked := env.stamp(drop.QuoteAuthorizationID)
	require.NotZero(t, revoked.DeleteDate)
	require.True(t, revoked.Finished)
	require.EqualValues(t, 1, env.quoteCount())

	deletes := env.deleteTasks()
	require.Len(t, deletes, 1)
	require.Equal(t, []string{stranger}, deletes[0]["to"])

	// A second pass changes nothing
	require.NoError(t, env.service.RevokeUnlessQuotable(env.session, &env.stream))
	require.Empty(t, env.deleteTasks())
	require.EqualValues(t, 1, env.quoteCount())

	// Closing quoting revokes the rest
	env.stream.QuotePolicy = model.QuotePolicyNobody
	require.NoError(t, env.service.RevokeUnlessQuotable(env.session, &env.stream))
	require.EqualValues(t, 0, env.quoteCount())
	require.Len(t, env.deleteTasks(), 1)
}

// TestQuoteAuthorization_ReceiveQuoteAnnounce binds a dd4b quote to the sender who signed it, and records it only
// when the policy approves
func TestQuoteAuthorization_ReceiveQuoteAnnounce(t *testing.T) {

	const alice = "https://remote.example/users/alice"
	const mallory = "https://remote.example/users/mallory"

	// run delivers an Announce of the Stream, signed by `signed`, with `overrides` applied to the document
	run := func(t *testing.T, env *quoteTestEnv, signed string, overrides mapof.Any) bool {

		document := mapof.Any{"id": alice + "/announces/1", "type": "Announce", "actor": alice, "object": env.stream.URL, "content": "<p>Worth reading</p>", "visibility": "public"}

		for key, value := range overrides {
			document[key] = value
		}

		recorded, err := env.service.ReceiveQuoteAnnounce(env.session, &env.user, signed, streams.NewDocument(document), streams.NewDocument(mapof.Any{"id": env.stream.URL}))
		require.NoError(t, err)
		return recorded
	}

	assertNothing := func(t *testing.T, env *quoteTestEnv) {
		require.Empty(t, env.stamps(), "no row")
		require.Empty(t, env.streams.added, "nothing in shares")
		require.EqualValues(t, 0, env.quoteCount(), "nothing counted")
		require.Zero(t, env.notifier.calls, "nobody notified")
	}

	t.Run("approved: recorded, listed in shares, counted and notified once", func(t *testing.T) {
		env := newQuoteTestEnv(t)

		require.True(t, run(t, env, alice, nil))
		require.True(t, run(t, env, alice, nil), "a repeated delivery")

		stamps := env.stamps()
		require.Len(t, stamps, 1)
		require.Equal(t, model.QuoteKindFEP_dd4b, stamps[0].Kind)
		require.Equal(t, alice, stamps[0].QuoterActorID)
		require.EqualValues(t, 1, env.quoteCount())
		require.Equal(t, 1, env.notifier.calls)
		require.Equal(t, []string{alice + "/announces/1", alice + "/announces/1"}, env.streams.added, "listing the same item again changes nothing")
	})

	t.Run("refused by the policy: recorded nowhere", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		env.streams.setPolicy(env.stream, model.QuotePolicyNobody)

		require.True(t, run(t, env, alice, nil), "it is still a quote of a local Stream, so nothing more is recorded for it")
		assertNothing(t, env)
	})

	t.Run("refused by the author's rules", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		env.filter(model.RuleActionBlock, model.ActorMatchKeys(alice)[0])

		require.True(t, run(t, env, alice, nil))
		assertNothing(t, env)
	})

	t.Run("the fetched document names another actor than the sender", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		env.follow(mallory)
		env.streams.setPolicy(env.stream, model.QuotePolicyFollowers)

		require.True(t, run(t, env, alice, mapof.Any{"actor": mallory}), "naming a follower must not borrow their consent")
		assertNothing(t, env)
	})

	t.Run("the sender is not the actor the document names", func(t *testing.T) {
		env := newQuoteTestEnv(t)

		require.True(t, run(t, env, mallory, nil))
		assertNothing(t, env)
	})

	t.Run("the Announce quotes another post", func(t *testing.T) {
		env := newQuoteTestEnv(t)

		require.True(t, run(t, env, alice, mapof.Any{"object": quoteTestHost + "/another-post"}))
		assertNothing(t, env)
	})

	t.Run("the Announce is on another origin than the sender", func(t *testing.T) {
		env := newQuoteTestEnv(t)

		require.True(t, run(t, env, alice, mapof.Any{"id": "https://elsewhere.example/announces/1"}))
		assertNothing(t, env)
	})

	t.Run("a post that is not this author's is not recorded", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		other := model.NewUser()

		document := streams.NewDocument(mapof.Any{"id": alice + "/announces/1", "type": "Announce", "actor": alice, "object": env.stream.URL, "content": "<p>Hi</p>"})
		recorded, err := env.service.ReceiveQuoteAnnounce(env.session, &other, alice, document, streams.NewDocument(mapof.Any{"id": env.stream.URL}))
		require.NoError(t, err)
		require.False(t, recorded)
		assertNothing(t, env)
	})
}

// TestQuoteAuthorization_GrantRetries makes good what a failed first attempt left undone, without counting or
// notifying twice
func TestQuoteAuthorization_GrantRetries(t *testing.T) {

	const alice = "https://remote.example/users/alice"

	t.Run("a stamp inserted before the count failed is counted by the retry", func(t *testing.T) {
		env := newQuoteTestEnv(t)

		// The first attempt's insert, with nothing after it
		_, inserted, err := queries.UpsertQuoteAuthorization(env.ctx, env.session.Collection("QuoteAuthorization"), queries.QuoteAuthorizationGrant{
			UserID: env.user.UserID, StreamID: env.stream.StreamID, TargetURL: env.stream.URL, QuoteURI: alice + "/statuses/1", QuoterActorID: alice,
		}, 1)
		require.NoError(t, err)
		require.True(t, inserted)
		require.EqualValues(t, 0, env.quoteCount())

		first, err := env.service.Grant(env.session, &env.user, &env.stream, quotePostDocument(alice+"/statuses/1"), alice, "", model.QuoteKindFEP044f)
		require.NoError(t, err)
		require.EqualValues(t, 1, env.quoteCount())

		_, err = env.service.Grant(env.session, &env.user, &env.stream, quotePostDocument(alice+"/statuses/1"), alice, "", model.QuoteKindFEP044f)
		require.NoError(t, err)
		require.EqualValues(t, 1, env.quoteCount(), "counted once, however often it is granted")
		require.True(t, env.stamp(first.QuoteAuthorizationID).Counted)
	})

	t.Run("a failed notification is sent by the retry, once", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		document := quotePostDocument(alice + "/statuses/1")
		authorization := env.grant(alice, alice+"/statuses/1", model.QuoteKindFEP044f)

		env.notifier.err = derp.Internal("test", "notification service is down")
		require.Error(t, env.service.notifyOnce(env.session, &env.user, &authorization, document, document, &env.stream))
		require.False(t, env.stamp(authorization.QuoteAuthorizationID).Notified, "the claim is given back, so a retry sends it")

		env.notifier.err = nil
		require.NoError(t, env.service.notifyOnce(env.session, &env.user, &authorization, document, document, &env.stream))
		require.NoError(t, env.service.notifyOnce(env.session, &env.user, &authorization, document, document, &env.stream))
		require.Equal(t, 1, env.notifier.calls)
	})

	t.Run("a quote Announce whose notification failed is completed by redelivery", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		announce := streams.NewDocument(mapof.Any{"id": alice + "/announces/1", "type": "Announce", "actor": alice, "object": env.stream.URL, "content": "<p>Hi</p>", "visibility": "public"})
		quoted := streams.NewDocument(mapof.Any{"id": env.stream.URL})

		env.notifier.err = derp.Internal("test", "notification service is down")
		_, err := env.service.ReceiveQuoteAnnounce(env.session, &env.user, alice, announce, quoted)
		require.Error(t, err, "the task fails, so the queue retries it with backoff")
		require.EqualValues(t, 1, env.quoteCount(), "the consent and the count stand")

		env.notifier.err = nil
		_, err = env.service.ReceiveQuoteAnnounce(env.session, &env.user, alice, announce, quoted)
		require.NoError(t, err)
		require.EqualValues(t, 1, env.quoteCount())
		require.Equal(t, 1, env.notifier.calls)
		require.Len(t, env.stamps(), 1)
	})
}

// TestQuoteAuthorization_RevokeRetries finishes a revocation that failed partway, whoever asks next, doing each
// effect once
func TestQuoteAuthorization_RevokeRetries(t *testing.T) {

	const alice = "https://remote.example/users/alice"

	t.Run("a dd4b revocation that failed taking the Announce out of shares", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		authorization := env.grant(alice, alice+"/announces/1", model.QuoteKindFEP_dd4b)
		require.EqualValues(t, 1, env.quoteCount())

		env.streams.removeErr = derp.Internal("test", "database is down")
		require.Error(t, env.service.Detach(env.session, env.user.UserID, authorization.QuoteAuthorizationID))

		stored := env.stamp(authorization.QuoteAuthorizationID)
		require.NotZero(t, stored.DeleteDate, "it is revoked")
		require.False(t, stored.Finished, "but not finished")
		require.EqualValues(t, 0, env.quoteCount(), "uncounted once")

		queued := false
		for _, task := range env.tasks.Drain() {
			if task.Name == TaskFinishQuoteRevoke {
				queued = true
				require.Equal(t, authorization.QuoteAuthorizationID.Hex(), task.Arguments.GetString("quoteAuthorizationId"))
			}
		}
		require.True(t, queued, "a task is queued, and the queue retries it with backoff")

		// The same request again finishes it, rather than finding nothing to do
		env.streams.removeErr = nil
		require.NoError(t, env.service.Detach(env.session, env.user.UserID, authorization.QuoteAuthorizationID))
		require.Equal(t, []string{authorization.QuoteURI}, env.streams.removed)
		require.True(t, env.stamp(authorization.QuoteAuthorizationID).Finished)
		require.EqualValues(t, 0, env.quoteCount(), "not uncounted twice")

		// ...and another changes nothing
		require.NoError(t, env.service.Detach(env.session, env.user.UserID, authorization.QuoteAuthorizationID))
		require.EqualValues(t, 0, env.quoteCount())
	})

	t.Run("a stamp soft-deleted before anything else ran is finished by the next Stream save", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		authorization := env.grant(alice, alice+"/statuses/1", model.QuoteKindFEP044f)

		// The first attempt died right after the soft delete
		require.NoError(t, queries.QuoteAuthorizationRevoke(env.ctx, env.session.Collection("QuoteAuthorization"), authorization.QuoteAuthorizationID, 5))
		require.EqualValues(t, 1, env.quoteCount())

		require.NoError(t, env.service.RevokeUnlessQuotable(env.session, &env.stream))

		require.True(t, env.stamp(authorization.QuoteAuthorizationID).Finished)
		require.EqualValues(t, 0, env.quoteCount())

		deletes := env.deleteTasks()
		require.Len(t, deletes, 1, "the quoter is told")
		require.Equal(t, []string{alice}, deletes[0]["to"])

		// Finishing again, from the task or another save, sends nothing more
		require.NoError(t, env.service.FinishRevoke(env.session, env.user.UserID, authorization.QuoteAuthorizationID))
		require.NoError(t, env.service.RevokeForStream(env.session, &env.stream))
		require.Empty(t, env.deleteTasks())
		require.EqualValues(t, 0, env.quoteCount())
	})

	t.Run("FinishRevoke ignores a stamp that is live, missing, or another author's", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		authorization := env.grant(alice, alice+"/statuses/1", model.QuoteKindFEP044f)

		require.NoError(t, env.service.FinishRevoke(env.session, env.user.UserID, authorization.QuoteAuthorizationID), "live")
		require.NoError(t, env.service.FinishRevoke(env.session, env.user.UserID, primitive.NewObjectID()), "missing")
		require.EqualValues(t, 1, env.quoteCount())
		require.Zero(t, env.stamp(authorization.QuoteAuthorizationID).DeleteDate)

		require.NoError(t, queries.QuoteAuthorizationRevoke(env.ctx, env.session.Collection("QuoteAuthorization"), authorization.QuoteAuthorizationID, 5))
		require.NoError(t, env.service.FinishRevoke(env.session, primitive.NewObjectID(), authorization.QuoteAuthorizationID), "another author's")
		require.False(t, env.stamp(authorization.QuoteAuthorizationID).Finished)
		require.EqualValues(t, 1, env.quoteCount())
	})

	t.Run("an author cannot detach another author's stamp", func(t *testing.T) {
		env := newQuoteTestEnv(t)
		authorization := env.grant(alice, alice+"/statuses/1", model.QuoteKindFEP044f)

		err := env.service.Detach(env.session, primitive.NewObjectID(), authorization.QuoteAuthorizationID)
		require.True(t, derp.IsNotFound(err))
		require.Zero(t, env.stamp(authorization.QuoteAuthorizationID).DeleteDate)
	})
}

// TestNewsFeed_SetQuoteState_KeepsRevoked keeps a revocation that arrives while a verification is running
func TestNewsFeed_SetQuoteState_KeepsRevoked(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	session := newStreamTokenSession(t, database)
	service := &NewsFeed{}

	userID := primitive.NewObjectID()
	insert := func(url string, state string) {
		_, err := database.Collection("NewsFeed").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "userId": userID, "url": url, "deleteDate": 0, "quoteState": state})
		require.NoError(t, err)
	}
	stateOf := func(url string) string {
		var stored bson.M
		require.NoError(t, database.Collection("NewsFeed").FindOne(ctx, bson.M{"url": url}).Decode(&stored))
		return stored["quoteState"].(string)
	}

	insert("https://remote.example/pending", model.QuoteStatePending)
	insert("https://remote.example/revoked", model.QuoteStateRevoked)

	const stamp = "https://local.example/@abc/pub/quoteAuthorizations/1"

	require.NoError(t, service.SetQuoteState(session, userID, "https://remote.example/pending", "https://local.example/post", model.QuoteStateAccepted, stamp))
	require.Equal(t, model.QuoteStateAccepted, stateOf("https://remote.example/pending"))

	// A verification that read the stamp before its Delete arrived writes "accepted" afterwards
	require.NoError(t, service.SetQuoteState(session, userID, "https://remote.example/revoked", "https://local.example/post", model.QuoteStateAccepted, stamp))
	require.Equal(t, model.QuoteStateRevoked, stateOf("https://remote.example/revoked"))
}

// TestQuoteAuthorizationClaim hands each flag to one caller at a time, and refuses a flag it does not know
func TestQuoteAuthorizationClaim(t *testing.T) {

	env := newQuoteTestEnv(t)
	authorization := env.grant("https://remote.example/users/alice", "https://remote.example/users/alice/statuses/1", model.QuoteKindFEP044f)
	collection := env.session.Collection("QuoteAuthorization")

	claim := func(flag string, value bool) bool {
		claimed, err := queries.QuoteAuthorizationClaim(env.ctx, collection, authorization.QuoteAuthorizationID, flag, value)
		require.NoError(t, err)
		return claimed
	}

	require.True(t, claim(model.QuoteFlagNotified, true))
	require.False(t, claim(model.QuoteFlagNotified, true), "already claimed")
	require.True(t, claim(model.QuoteFlagNotified, false), "given back")
	require.False(t, claim(model.QuoteFlagNotified, false), "already given back")

	// A row written before the flags existed reads as FALSE for each
	_, err := env.database.Collection("QuoteAuthorization").UpdateOne(env.ctx, bson.M{"_id": authorization.QuoteAuthorizationID}, bson.M{"$unset": bson.M{"notified": ""}})
	require.NoError(t, err)
	require.False(t, claim(model.QuoteFlagNotified, false))
	require.True(t, claim(model.QuoteFlagNotified, true))

	_, err = queries.QuoteAuthorizationClaim(env.ctx, collection, authorization.QuoteAuthorizationID, "deleteDate", true)
	require.Error(t, err, "only the stamp's own flags can be claimed")
}
