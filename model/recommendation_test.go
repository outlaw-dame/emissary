package model

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/benpate/rosetta/schema"
	"github.com/stretchr/testify/require"
)

// TestNormalizeRecommendationText keeps notes plain text: tags are stripped, the ends trimmed, and a long note
// is cut at a character boundary, never inside a multi-byte rune
func TestNormalizeRecommendationText(t *testing.T) {

	require.Equal(t, "Read her on cities", NormalizeRecommendationText("  <p>Read her <b>on cities</b></p> ", 500))
	require.Equal(t, "", NormalizeRecommendationText("<script></script>", 500))

	long := strings.Repeat("é", RecommendationNoteMaxLength+20)
	result := NormalizeRecommendationText(long, RecommendationNoteMaxLength)
	require.True(t, utf8.ValidString(result))
	require.Equal(t, RecommendationNoteMaxLength, utf8.RuneCountInString(result))
}

// TestRecommendation_Schema validates a whole row, refuses a note past the limit, and requires the owner and
// the actor
func TestRecommendation_Schema(t *testing.T) {

	s := schema.New(RecommendationSchema())

	recommendation := NewRecommendation()
	recommendation.UserID = NewUser().UserID
	recommendation.ActorID = "https://remote.example/users/writer"
	recommendation.Note = "Plain text"
	_, err := s.Validate(&recommendation)
	require.NoError(t, err)

	recommendation.Note = strings.Repeat("a", RecommendationNoteMaxLength+1)
	_, err = s.Validate(&recommendation)
	require.Error(t, err)

	recommendation.Note = ""
	recommendation.ActorID = ""
	_, err = s.Validate(&recommendation)
	require.Error(t, err)
}

// TestRecommendationItem_IsHidden hides a row that its account removed itself from, or that it now refuses
func TestRecommendationItem_IsHidden(t *testing.T) {

	require.False(t, RecommendationItem{}.IsHidden())
	require.True(t, RecommendationItem{Recommendation: Recommendation{RemovedDate: 1}}.IsHidden())
	require.True(t, RecommendationItem{IsOptedOut: true}.IsHidden())
}

// TestRemoteProfile_RefusesRecommendation refuses only an explicit FALSE, an opt-out marker, or a bot.  An
// account that publishes no flags, or one that is quiet, may still be put on a list by hand.
func TestRemoteProfile_RefusesRecommendation(t *testing.T) {

	yes, no := true, false

	require.False(t, NewRemoteProfile().RefusesRecommendation(), "nothing published")
	require.False(t, RemoteProfile{Discoverable: &yes, Indexable: &yes, CanFeature: &yes}.RefusesRecommendation())
	require.False(t, RemoteProfile{ActiveUntil: 0}.RefusesRecommendation(), "quiet accounts are not refusals")

	require.True(t, RemoteProfile{Discoverable: &no}.RefusesRecommendation())
	require.True(t, RemoteProfile{Indexable: &no}.RefusesRecommendation())
	require.True(t, RemoteProfile{CanFeature: &no}.RefusesRecommendation())
	require.True(t, RemoteProfile{IsOptedOut: true}.RefusesRecommendation())
	require.True(t, RemoteProfile{OptOutMarkers: []string{"nobot"}}.RefusesRecommendation())
	require.True(t, RemoteProfile{IsBot: true}.RefusesRecommendation())
}

// TestUser_RecommendFields reads and writes the Recommends fields through the User schema, as a settings form
// does: allowRecommend is the inverse of noRecommend, and the list's name and description are bounded
func TestUser_RecommendFields(t *testing.T) {

	s := schema.New(UserSchema())
	user := NewUser()

	value, err := s.Get(&user, "allowRecommend")
	require.NoError(t, err)
	require.Equal(t, true, value, "every User may be recommended until they say otherwise")

	require.NoError(t, s.Set(&user, "allowRecommend", false))
	require.True(t, user.NoRecommend)

	require.NoError(t, s.Set(&user, "allowRecommend", true))
	require.False(t, user.NoRecommend)

	require.NoError(t, s.Set(&user, "noRecommend", true))
	require.True(t, user.NoRecommend)

	require.NoError(t, s.Set(&user, "recommendsName", "Who we read"))
	require.Equal(t, "Who we read", user.RecommendsName)

	require.NoError(t, s.Set(&user, "recommendsSummary", "Writers we like.\nAll of them."))
	require.Equal(t, "Writers we like.\nAll of them.", user.RecommendsSummary)

	// A name past the limit does not validate
	user.DisplayName = "Writer"
	user.Username = "writer"
	user.EmailAddress = "writer@example.test"
	_, err = s.Validate(&user)
	require.NoError(t, err)

	user.RecommendsName = strings.Repeat("a", RecommendsNameMaxLength+1)
	_, err = s.Validate(&user)
	require.Error(t, err)
}

// TestNotification_RecommendChannel surfaces a RECOMMEND through the FOLLOW channel, and has no Mastodon type
func TestNotification_RecommendChannel(t *testing.T) {

	notification := NewNotification()
	notification.Type = NotificationTypeRecommend

	require.Equal(t, []string{NotificationChannelRecommend}, notification.Channels())
	require.Equal(t, "", notification.MastodonType())
}
