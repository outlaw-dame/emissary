package service

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
)

const readerTestAuthor = "https://remote.example.com/users/author"

// readerPost returns a post in the shape the client stack yields: no `to` or `cc`, a `visibility` word, and an
// attributedTo that has been expanded to an actor summary.  changes replaces or (with nil) removes properties.
func readerPost(changes map[string]any) streams.Document {

	value := map[string]any{
		vocab.PropertyID:           readerTestAuthor + "/posts/1",
		vocab.PropertyType:         vocab.ObjectTypeNote,
		vocab.PropertyAttributedTo: map[string]any{vocab.PropertyID: readerTestAuthor, vocab.PropertyType: vocab.ActorTypePerson},
		vocab.PropertyInReplyTo:    "",
		vocab.PropertyPublished:    time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"visibility":               "public",
	}

	for key, change := range changes {

		if change == nil {
			delete(value, key)
			continue
		}

		value[key] = change
	}

	return streams.NewDocument(value)
}

// TestCollectionPostAllowed keeps exactly the public, original, recent posts of the account itself
func TestCollectionPostAllowed(t *testing.T) {

	now := time.Now()
	maxAge := collectionReaderMaxAge
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }

	tests := []struct {
		name    string
		changes map[string]any
		want    bool
	}{
		{"a public note", nil, true},
		{"a public article", map[string]any{vocab.PropertyType: vocab.ObjectTypeArticle}, true},
		{"a question (a poll)", map[string]any{vocab.PropertyType: vocab.ActivityTypeQuestion}, true},
		{"a post that still carries `to` Public and no visibility word", map[string]any{"visibility": nil, vocab.PropertyTo: []any{vocab.NamespaceActivityStreamsPublic}}, true},

		{"followers only", map[string]any{"visibility": "private"}, false},
		{"unlisted", map[string]any{"visibility": "unlisted"}, false},
		{"direct", map[string]any{"visibility": "direct"}, false},
		{"no audience at all", map[string]any{"visibility": nil}, false},
		{"the word wins over a Public `to`", map[string]any{"visibility": "private", vocab.PropertyTo: []any{vocab.NamespaceActivityStreamsPublic}}, false},

		{"a reply", map[string]any{vocab.PropertyInReplyTo: readerTestAuthor + "/posts/0"}, false},
		{"a boost", map[string]any{vocab.PropertyType: vocab.ActivityTypeAnnounce}, false},
		{"a Like", map[string]any{vocab.PropertyType: vocab.ActivityTypeLike}, false},
		{"a tombstone", map[string]any{vocab.PropertyType: vocab.ObjectTypeTombstone}, false},
		{"a profile", map[string]any{vocab.PropertyType: vocab.ActorTypePerson}, false},

		{"an id on another origin", map[string]any{vocab.PropertyID: "https://evil.example/n/1"}, false},
		{"the same host on another port", map[string]any{vocab.PropertyID: "https://remote.example.com:8443/posts/1"}, false},
		{"the same host over http", map[string]any{vocab.PropertyID: "http://remote.example.com/users/author/posts/1"}, false},
		{"no id", map[string]any{vocab.PropertyID: nil}, false},
		{"written by someone else", map[string]any{vocab.PropertyAttributedTo: map[string]any{vocab.PropertyID: "https://remote.example.com/users/other"}}, false},
		{"written by no one", map[string]any{vocab.PropertyAttributedTo: nil}, false},

		{"older than the limit", map[string]any{vocab.PropertyPublished: stamp(now.Add(-maxAge - time.Hour))}, false},
		{"just inside the limit", map[string]any{vocab.PropertyPublished: stamp(now.Add(-maxAge + time.Hour))}, true},
		{"dated a week ahead", map[string]any{vocab.PropertyPublished: stamp(now.Add(7 * 24 * time.Hour))}, false},
		{"dated a minute ahead (clock drift)", map[string]any{vocab.PropertyPublished: stamp(now.Add(time.Minute))}, true},
		{"dated ten minutes ahead", map[string]any{vocab.PropertyPublished: stamp(now.Add(10 * time.Minute))}, false},
		{"no date", map[string]any{vocab.PropertyPublished: nil}, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.want, CollectionPostAllowed(readerPost(test.changes), readerTestAuthor, now, maxAge))
		})
	}

	t.Run("no author to compare with", func(t *testing.T) {
		require.False(t, CollectionPostAllowed(readerPost(nil), "", now, maxAge))
	})
}

// TestBackoffDelay doubles from the base, stops at the ceiling, and cannot overflow
func TestBackoffDelay(t *testing.T) {

	require.Equal(t, 30*time.Minute, backoffDelay(0), "a count below one is treated as the first failure")
	require.Equal(t, 30*time.Minute, backoffDelay(-5))
	require.Equal(t, 30*time.Minute, backoffDelay(1))
	require.Equal(t, time.Hour, backoffDelay(2))
	require.Equal(t, 2*time.Hour, backoffDelay(3))
	require.Equal(t, 4*time.Hour, backoffDelay(4))
	require.Equal(t, 16*time.Hour, backoffDelay(6))
	require.Equal(t, 24*time.Hour, backoffDelay(7))

	for _, failures := range []int{20, 64, 1000, 1 << 30} {
		require.Equal(t, collectionReaderBackoffMax, backoffDelay(failures), "failures: %d", failures)
	}
}

// TestJitterQuarter stays within a quarter either way, and does spread
func TestJitterQuarter(t *testing.T) {

	base := 4 * time.Hour
	low, high := time.Duration(float64(base)*0.75), time.Duration(float64(base)*1.25)
	seen := make(map[time.Duration]bool)

	for range 500 {
		value := jitterQuarter(base)
		require.GreaterOrEqual(t, value, low)
		require.LessOrEqual(t, value, high)
		seen[value] = true
	}

	require.Greater(t, len(seen), 100, "the same delay every time is no jitter")
}

// TestReadableActorID refuses anything that is not a plain web address with a host, and http unless it is allowed
func TestReadableActorID(t *testing.T) {

	for _, good := range []string{"https://remote.example/users/a", "https://127.0.0.1:8080/users/a"} {
		require.True(t, isReadableActorID(good, false), good)
		require.True(t, isReadableActorID(good, true), good)
	}

	for _, http := range []string{"http://127.0.0.1:8080/users/a", "http://remote.example/users/a"} {
		require.False(t, isReadableActorID(http, false), "http is refused by default: "+http)
		require.True(t, isReadableActorID(http, true), "http is allowed on a local instance: "+http)
	}

	for _, bad := range []string{"", "remote.example/users/a", "ftp://remote.example/a", "file:///etc/passwd", "javascript:alert(1)", "https://", "http://", "https://user:pass@remote.example/a", "http://user:pass@remote.example/a", "https://remote.example/a\n", "urn:uuid:1234"} {
		require.False(t, isReadableActorID(bad, false), bad)
		require.False(t, isReadableActorID(bad, true), bad)
	}
}

// TestCollectionReader_IsReadableActorIDFollowsAllowHTTP ties the rule to the instance setting, and refuses http
// when the setting was never wired
func TestCollectionReader_IsReadableActorIDFollowsAllowHTTP(t *testing.T) {

	const plain = "http://member.example/users/a"

	reader := &CollectionReader{}
	require.False(t, reader.isReadableActorID(plain), "no setting means no http")

	reader.allowHTTP = func() bool { return false }
	require.False(t, reader.isReadableActorID(plain))
	require.True(t, reader.isReadableActorID("https://member.example/users/a"))

	reader.allowHTTP = func() bool { return true }
	require.True(t, reader.isReadableActorID(plain))
}

// TestCollectionReader_WarnsOnceAboutAnUnrecognizedSwitch logs one warning per value, none for a recognized one,
// and still leaves the reader on
func TestCollectionReader_WarnsOnceAboutAnUnrecognizedSwitch(t *testing.T) {

	buffer := &bytes.Buffer{}
	previous := log.Logger
	log.Logger = zerolog.New(buffer)
	t.Cleanup(func() { log.Logger = previous })

	reader := &CollectionReader{}
	domain := func(value string) *model.Domain {
		result := model.NewDomain()
		result.Data = mapof.String{model.DomainDataSavedCollectionReader: value}
		return &result
	}

	for _, value := range []string{"", "on", "TRUE", " yes ", "off", "Disabled", "0"} {
		reader.domainSettings(domain(value))
	}
	require.Empty(t, buffer.String(), "recognized values are not warned about")

	for range 5 {
		require.True(t, reader.domainSettings(domain("disable")).Enabled, "an unrecognized value keeps the reader on")
	}
	require.Equal(t, 1, strings.Count(buffer.String(), "not recognized"), "one warning however many cycles")
	require.Contains(t, buffer.String(), `"value":"disable"`)

	reader.domainSettings(domain("none"))
	require.Equal(t, 2, strings.Count(buffer.String(), "not recognized"), "a different value warns once more")

	// A long value is cut short so the log line stays small
	reader.domainSettings(domain(strings.Repeat("x", 500)))
	require.NotContains(t, buffer.String(), strings.Repeat("x", 65))
}

// TestActorHost counts a server once, whatever its capitalization
func TestActorHost(t *testing.T) {
	require.Equal(t, "remote.example", actorHost("https://Remote.Example/users/a"))
	require.Equal(t, actorHost("https://remote.example/users/a"), actorHost("https://REMOTE.example/users/b"))
	require.Equal(t, "127.0.0.1:8080", actorHost("http://127.0.0.1:8080/x"))
	require.NotEqual(t, actorHost("http://127.0.0.1:8080/x"), actorHost("http://127.0.0.1:8081/x"))
}

// TestActorWithdrew_LocalUserIndexable pins that the reader and the lists judge a User on this server alike.  The
// reader reads a local member through the same public actor document as any other, and that document publishes
// `indexable` from the User's search setting, which is off by default.  The reader reads `indexable: false` as a
// refusal, and so do Add and every listing (model.User.RefusesRecommendation), so a local account that does not let
// search engines index it is never listed, and the reader has nothing to withdraw.  Whatever the three settings,
// the document the reader sees and the predicate the lists use give the same answer.
func TestActorWithdrew_LocalUserIndexable(t *testing.T) {

	for _, noRecommend := range []bool{false, true} {
		for _, public := range []bool{false, true} {
			for _, indexable := range []bool{false, true} {

				user := model.NewUser()
				user.ProfileURL = "https://local.example/@pub"
				user.Username = "pub"
				user.AccountType = model.AccountTypeWriter
				user.IsPublic = public
				user.IsDiscoverable = true
				user.IsIndexable = indexable
				user.NoRecommend = noRecommend

				// A private or opted-out User is kept off lists by their own flags (the actor document of a private
				// User is not served), so the reader is only asked about a public one
				if public && !noRecommend {
					require.Equal(t, user.RefusesRecommendation(), actorWithdrew(streams.NewDocument(user.GetJSONLD())), "indexable=%v", indexable)
				}

				require.Equal(t, noRecommend || !public || !indexable, user.RefusesRecommendation())
			}
		}
	}
}
