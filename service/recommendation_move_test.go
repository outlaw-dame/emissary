package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/remote"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// moveClient reads documents from the fake servers through the same transport the client stack uses, so status
// codes and the Retry-After header reach VerifyMove as they do for a real server.  It never caches, as VerifyMove
// asks for.
type moveClient struct{}

func (moveClient) SetRootClient(streams.Client) {}

func (moveClient) Load(url string, _ ...any) (streams.Document, error) {

	value := mapof.NewAny()

	err := remote.Get(url).
		Accept("application/activity+json").
		AllowPrivateIPs(true).
		Result(&value).
		Send()

	if err != nil {
		return streams.NilDocument(), err
	}

	return streams.NewDocument(value), nil
}

func (moveClient) Save(streams.Document) error { return nil }
func (moveClient) Delete(string) error         { return nil }

// moveActors serves an old and a new account.  Each test changes the pieces it needs.
type moveActors struct {
	fed      *fedServer
	old, new string
}

func newMoveActors(t *testing.T) moveActors {

	t.Helper()

	fed := newFedServer(t)
	actors := moveActors{fed: fed, old: fed.actorID("old"), new: fed.actorID("new")}

	actors.serveOld(actors.new)
	actors.serveNew(actors.old)

	return actors
}

// serveOld answers for the old account, which says it moved to `movedTo` (nothing when empty)
func (actors moveActors) serveOld(movedTo string) {

	document := mapof.Any{"id": actors.old, "type": "Person"}

	if movedTo != "" {
		document["movedTo"] = movedTo
	}

	actors.fed.serve("/users/old", document)
}

// serveNew answers for the new account, which lists `alias` as another of its names (nothing when empty)
func (actors moveActors) serveNew(alias string) {

	document := mapof.Any{"id": actors.new, "type": "Person"}

	if alias != "" {
		document["alsoKnownAs"] = []string{alias}
	}

	actors.fed.serve("/users/new", document)
}

// TestVerifyMove_BothHalvesMustAgree pins that a move is real only when the old account names the new one AND
// the new one names the old one, and that each way of falling short changes nothing
func TestVerifyMove_BothHalvesMustAgree(t *testing.T) {

	t.Run("RealMove", func(t *testing.T) {
		actors := newMoveActors(t)
		moved, err := VerifyMove(moveClient{}, actors.old)
		require.NoError(t, err)
		require.Equal(t, actors.new, moved)
	})

	t.Run("OldSaysItMovedButNewDoesNotClaimIt", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveNew("") // anyone can say they moved to someone else's account
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("NewClaimsOldButOldNeverMoved", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveOld("") // anyone can claim someone else's account as an alias
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("NewClaimsSomeoneElse", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveNew("https://elsewhere.example/users/other")
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("NewAccountMovedOnToAnAccountThatDoesNotAgree", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []string{actors.old}, "movedTo": actors.fed.actorID("third")})
		actors.fed.serve("/users/third", mapof.Any{"id": actors.fed.actorID("third"), "type": "Person"}) // does not claim the second account back
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("MovedToItself", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveOld(actors.old)
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("MovedToSomethingThatIsNotAnAddress", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveOld("javascript:alert(1)")
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("DocumentIsAnotherAccounts", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.fed.actorID("someone-else"), "type": "Person", "alsoKnownAs": []string{actors.old}})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("OldDocumentIsAnotherAccounts", func(t *testing.T) {
		actors := newMoveActors(t)
		// The address answers with a different actor's document, as a proxy or redirect could, and that one says it moved
		actors.fed.serve("/users/old", mapof.Any{"id": actors.fed.actorID("someone-else"), "type": "Person", "movedTo": actors.new})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.False(t, IsMoveNotAgreedYet(err))
		require.Zero(t, actors.fed.hitsFor("/users/new"), "the new account is not read for a document that is not the old account's")
	})

	t.Run("OldDocumentIsNotAnActor", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/old", mapof.Any{"id": actors.old, "type": "Note", "movedTo": actors.new})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.Zero(t, actors.fed.hitsFor("/users/new"))
	})

	t.Run("NewAccountIsNotAnActor", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Note", "alsoKnownAs": []string{actors.old}})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("AliasMayBeAnObject", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []any{mapof.Any{"id": actors.old}}})
		moved, err := VerifyMove(moveClient{}, actors.old)
		require.NoError(t, err)
		require.Equal(t, actors.new, moved)
	})
}

// TestVerifyMove_FailuresSayWhetherToRetry pins which failures a retry can fix (a server that is down or busy)
// and which it cannot (an account that is gone or refuses to be read)
func TestVerifyMove_FailuresSayWhetherToRetry(t *testing.T) {

	cases := []struct {
		name      string
		code      int
		permanent bool
		throttled bool
	}{
		{"NotFound", http.StatusNotFound, true, false},
		{"Gone", http.StatusGone, true, false},
		{"Forbidden", http.StatusForbidden, true, false},
		{"TooManyRequests", http.StatusTooManyRequests, false, true},
		{"ServerError", http.StatusInternalServerError, false, false},
		{"Unavailable", http.StatusServiceUnavailable, false, false},
	}

	for _, test := range cases {

		t.Run("NewAccount"+test.name, func(t *testing.T) {
			actors := newMoveActors(t)
			actors.fed.status("/users/new", test.code, map[string]string{"Retry-After": "30"})
			_, err := VerifyMove(moveClient{}, actors.old)
			requireRetryClass(t, err, test.permanent, test.throttled)
		})

		t.Run("OldAccount"+test.name, func(t *testing.T) {
			actors := newMoveActors(t)
			actors.fed.status("/users/old", test.code, map[string]string{"Retry-After": "30"})
			_, err := VerifyMove(moveClient{}, actors.old)
			requireRetryClass(t, err, test.permanent, test.throttled)
		})
	}
}

// TestVerifyMove_OnlyAMissingBackLinkCanHeal pins which refusals are worth trying again later.  A new account
// that has not listed the old one yet may do so shortly; every other refusal is final.
func TestVerifyMove_OnlyAMissingBackLinkCanHeal(t *testing.T) {

	t.Run("NewAccountDoesNotListTheOldOneYet", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveNew("")
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "still a refusal when it is not tried again: %v", err)
		require.True(t, IsMoveNotAgreedYet(err), "%v", err)
	})

	t.Run("ALaterHopDoesNotListThePreviousOneYet", func(t *testing.T) {
		actors := newMoveActors(t)
		third := actors.fed.actorID("third")
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []string{actors.old}, "movedTo": third})
		actors.fed.serve("/users/third", mapof.Any{"id": third, "type": "Person"})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, IsMoveNotAgreedYet(err), "%v", err)
	})

	t.Run("OldAccountNeverMoved", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveOld("")
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err))
		require.False(t, IsMoveNotAgreedYet(err))
	})

	t.Run("NewAccountIsSomeoneElsesDocument", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.fed.actorID("other"), "type": "Person"})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.False(t, IsMoveNotAgreedYet(err))
	})

	t.Run("ALoopAndATrailThatIsTooLong", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.serveOld(actors.old)
		_, err := VerifyMove(moveClient{}, actors.old)
		require.False(t, IsMoveNotAgreedYet(err))

		long, _ := trail(t, recommendationMoveMaxHops+1)
		_, err = VerifyMove(moveClient{}, long.old)
		require.False(t, IsMoveNotAgreedYet(err))
	})

	t.Run("ATransportFailureIsNotARefusal", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.status("/users/new", http.StatusServiceUnavailable, nil)
		_, err := VerifyMove(moveClient{}, actors.old)
		require.False(t, IsMoveNotAgreedYet(err))
	})
}

// TestMoveRetryDelay doubles from the base, stays within 20% of it, and cannot be pushed past the last step
func TestMoveRetryDelay(t *testing.T) {

	for attempt := 1; attempt <= recommendationMoveMaxRetries; attempt++ {

		expected := recommendationMoveRetryBase << (attempt - 1)

		for range 200 {
			delay := moveRetryDelay(attempt)
			require.GreaterOrEqual(t, delay, expected*8/10, "attempt %d", attempt)
			require.LessOrEqual(t, delay, expected*12/10, "attempt %d", attempt)
		}
	}

	// Jitter: accounts that moved together do not all come back on the same second
	distinct := map[time.Duration]bool{}
	for range 50 {
		distinct[moveRetryDelay(2)] = true
	}
	require.Greater(t, len(distinct), 10)

	require.LessOrEqual(t, moveRetryDelay(1000), (recommendationMoveRetryBase<<(recommendationMoveMaxRetries-1))*12/10)
	require.GreaterOrEqual(t, moveRetryDelay(-3), recommendationMoveRetryBase*8/10)

	// The whole schedule is a few hours, as asked
	var total time.Duration
	for attempt := 1; attempt <= recommendationMoveMaxRetries; attempt++ {
		total += recommendationMoveRetryBase << (attempt - 1)
	}
	require.Less(t, total, 6*time.Hour)
}

// requireRetryClass checks an error is the kind the task retries, waits out, or gives up on
func requireRetryClass(t *testing.T, err error, permanent bool, throttled bool) {

	t.Helper()
	require.Error(t, err)

	isThrottled, _ := derp.IsTooManyRequests(err)
	require.Equal(t, throttled, isThrottled, "%v", err)
	require.Equal(t, permanent, derp.IsClientError(err) && !isThrottled, "%v", err)
}

// TestTargetClaimsActor reads a bare string, a list, an object, and nothing
func TestTargetClaimsActor(t *testing.T) {

	const old = "https://old.example/users/a"

	claim := func(value any) bool {
		return TargetClaimsActor(streams.NewDocument(mapof.Any{"alsoKnownAs": value}), old)
	}

	require.True(t, claim(old))
	require.True(t, claim([]string{"https://x.example/y", old}))
	require.True(t, claim([]any{mapof.Any{"id": old}}))
	require.False(t, claim("https://old.example/users/b"))
	require.False(t, claim(nil))
	require.False(t, TargetClaimsActor(streams.NewDocument(mapof.Any{}), old))
}

// TestTargetClaimsActor_LocalUser pins a known gap.  A local User's actor document has no `alsoKnownAs` (the User
// model has no alias field) and no `movedTo`, even after the User is moved, so a Move whose target is a local User
// is never verified, and the Recommends list swap is refused as "not agreed yet".  If the model gains aliases,
// this test should change with it and FEDERATION.md should be updated.
func TestTargetClaimsActor_LocalUser(t *testing.T) {

	const old = "https://old.example/users/a"

	user := model.NewUser()
	user.ProfileURL = "https://new.example/@b"
	user.Username = "b"
	user.MovedTo = "https://third.example/users/c"

	document := user.GetJSONLD()
	require.NotContains(t, document, "alsoKnownAs")
	require.NotContains(t, document, "movedTo")
	require.False(t, TargetClaimsActor(streams.NewDocument(document), old))
}
