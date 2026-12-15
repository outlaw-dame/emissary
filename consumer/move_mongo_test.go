package consumer_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/consumer"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests cover a Move of any account that a Collection lists: the activity arrives, and the replacement of
// the old account on the lists that name it is queued only when the new account agrees.

// queuedMoves returns the old accounts that the spooled tasks ask to have replaced
func queuedMoves(tasks []queue.Task) []string {

	result := make([]string, 0, len(tasks))

	for _, task := range tasks {
		if task.Name == service.TaskRecommendationFollowMove {
			result = append(result, task.Arguments.GetString("actorId"))
		}
	}

	return result
}

// TestReceiveActivityPubMove_QueuesTheListReplacementOnlyWhenTheNewAccountAgrees runs the whole consumer against a
// real factory, with the new account served from a loopback server.  Taking the acceptMoveTarget call out of
// ReceiveActivityPubMove makes the second case fail, because nothing would check `alsoKnownAs` and nothing would
// queue the swap in the first.
func TestReceiveActivityPubMove_QueuesTheListReplacementOnlyWhenTheNewAccountAgrees(t *testing.T) {

	test := newFactoryTest(t)

	const oldActor = "https://old.example/users/a"

	owner, _ := test.user("paper", model.AccountTypeWriter)
	test.feature(owner, oldActor)

	remote := remoteServer(t, func(base string, path string) (string, bool) {

		switch path {

		case "/users/agrees":
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q,"alsoKnownAs":[%q]}`,
				base+path, base+path+"/inbox", oldActor), true

		case "/users/agreesWithUnlisted":
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q,"alsoKnownAs":["https://unlisted.example/users/z"]}`,
				base+path, base+path+"/inbox"), true

		case "/users/silent":
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q,"alsoKnownAs":["https://elsewhere.example/users/b"]}`,
				base+path, base+path+"/inbox"), true

		case "/notes/1":
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Note","alsoKnownAs":[%q]}`, base+path, oldActor), true
		}

		return "", false
	})

	move := func(target string) (queue.Result, []string) {
		session, spool := test.spooledSession()
		result := consumer.ReceiveActivityPubMove(test.domain, session, mapof.Any{"actor": oldActor, "object": oldActor, "target": target})
		return result, queuedMoves(spool.Drain())
	}

	t.Run("AgreeingAccountQueuesTheSwap", func(t *testing.T) {
		result, queued := move(remote.URL + "/users/agrees")
		require.Equal(t, []string{oldActor}, queued, "the swap is queued for the old account, and only for it")
		require.NoError(t, result.Error)
		require.Equal(t, queue.ResultStatusSuccess, result.Status)
	})

	t.Run("AccountThatDoesNotClaimTheOldOneQueuesNothing", func(t *testing.T) {
		result, queued := move(remote.URL + "/users/silent")
		require.Error(t, result.Error)
		require.Equal(t, queue.ResultStatusFailure, result.Status)
		require.Empty(t, queued)
	})

	t.Run("TargetThatIsNotAnActorQueuesNothing", func(t *testing.T) {
		result, queued := move(remote.URL + "/notes/1")
		require.Equal(t, queue.ResultStatusFailure, result.Status)
		require.Empty(t, queued)
	})

	t.Run("AccountsMayOnlyMoveThemselves", func(t *testing.T) {
		session, spool := test.spooledSession()
		result := consumer.ReceiveActivityPubMove(test.domain, session, mapof.Any{"actor": "https://mallory.example/users/m", "object": oldActor, "target": remote.URL + "/users/agrees"})
		require.Equal(t, queue.ResultStatusFailure, result.Status)
		require.Empty(t, queuedMoves(spool.Drain()))
	})

	t.Run("NoListNamesTheAccountSoNothingIsQueued", func(t *testing.T) {
		session, spool := test.spooledSession()
		const unlisted = "https://unlisted.example/users/z"

		result := consumer.ReceiveActivityPubMove(test.domain, session, mapof.Any{"actor": unlisted, "object": unlisted, "target": remote.URL + "/users/agreesWithUnlisted"})
		require.NoError(t, result.Error)
		require.Empty(t, queuedMoves(spool.Drain()), "the swap is queued only when some list names the account")
	})
}

// TestReceiveActivityPubMove_JudgesTheTargetOnAFreshCopy reads the target into the cache before it lists the
// mover, lets it publish the alias, and has the cached copy age past the move floor.  The Move must be judged on
// the new document.  Loading the target with the client's ordinary cached Load instead of
// service.LoadMoveDocument serves the old copy, and the Move is refused.
func TestReceiveActivityPubMove_JudgesTheTargetOnAFreshCopy(t *testing.T) {

	test := newFactoryTest(t)

	const oldActor = "https://old.example/users/a"

	owner, _ := test.user("paper", model.AccountTypeWriter)
	test.feature(owner, oldActor)

	var agrees atomic.Bool

	remote := remoteServer(t, func(base string, path string) (string, bool) {

		if path != "/users/late" {
			return "", false
		}

		if agrees.Load() {
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q,"alsoKnownAs":[%q]}`,
				base+path, base+path+"/inbox", oldActor), true
		}

		return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q}`, base+path, base+path+"/inbox"), true
	})

	target := remote.URL + "/users/late"

	// The target is read and cached while it does not list the mover
	_, err := test.domain.ActivityStream().AppClient().Load(target)
	require.NoError(t, err)

	// It then lists the mover, and the copy we hold is older than the floor but younger than a minute
	agrees.Store(true)

	aged, err := test.cache.Collection("Document").UpdateMany(t.Context(),
		bson.M{"urls": target},
		bson.M{"$inc": bson.M{"received": -int64((service.MoveDocumentMinAge + 15*time.Second).Seconds())}},
	)
	require.NoError(t, err)
	require.EqualValues(t, 1, aged.MatchedCount, "the target should be cached")

	session, spool := test.spooledSession()
	result := consumer.ReceiveActivityPubMove(test.domain, session, mapof.Any{"actor": oldActor, "object": oldActor, "target": target})

	require.NoError(t, result.Error)
	require.Equal(t, queue.ResultStatusSuccess, result.Status)
	require.Equal(t, []string{oldActor}, queuedMoves(spool.Drain()))
}

// TestRecommendationFollowMove_ReadsTheAttemptArgument runs the task against a real factory, with an old account
// that says it moved and a new one that does not list it yet.  That is the one refusal the service retries, up to
// four times, so the outcome shows which attempt the consumer handed over: a count under the limit ends the run
// successfully (a retry is queued), and a count at or past it is refused for good.  Missing, negative, and
// unreadable values mean a first run, and a huge one cannot extend the retries.
func TestRecommendationFollowMove_ReadsTheAttemptArgument(t *testing.T) {

	test := newFactoryTest(t)

	remote := remoteServer(t, func(base string, path string) (string, bool) {

		switch path {

		case "/users/old":
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q,"movedTo":%q}`,
				base+path, base+path+"/inbox", base+"/users/new"), true

		case "/users/new":
			return fmt.Sprintf(`{"@context":"https://www.w3.org/ns/activitystreams","id":%q,"type":"Person","inbox":%q}`, base+path, base+path+"/inbox"), true
		}

		return "", false
	})

	run := func(attempt any) queue.Result {

		args := mapof.Any{"hostname": "localhost", "actorId": remote.URL + "/users/old"}

		if attempt != nil {
			args["attempt"] = attempt
		}

		return consumer.RecommendationFollowMove(test.domain, args)
	}

	// The limit is the service's own: the last count that still retries is one below it
	for _, attempt := range []any{nil, 0, 1, 3, float64(3), "2", -7, -1 << 40, "not a number", ""} {
		result := run(attempt)
		require.NoError(t, result.Error, "attempt %v", attempt)
		require.Equal(t, queue.ResultStatusSuccess, result.Status, "attempt %v is still inside the retries", attempt)
	}

	for _, attempt := range []any{4, float64(4), "4", 5, 999, 1 << 40, int64(1) << 62} {
		result := run(attempt)
		require.Error(t, result.Error, "attempt %v", attempt)
		require.Equal(t, queue.ResultStatusFailure, result.Status, "attempt %v is past the retries", attempt)
	}

	// Nothing was written for any of them
	rows, err := test.database.Collection("Recommendation").CountDocuments(t.Context(), bson.M{"userId": primitive.NilObjectID})
	require.NoError(t, err)
	require.Zero(t, rows)
}
