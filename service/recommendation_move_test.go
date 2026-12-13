package service

import (
	"net/http"
	"testing"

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
