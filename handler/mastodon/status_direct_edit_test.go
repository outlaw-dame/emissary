package mastodon

import (
	"net/http"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// directQuestion returns a stored direct message carrying a poll with the provided choices
func directQuestion(multiple bool, choices ...string) streams.Document {

	options := make([]any, 0, len(choices))

	for _, choice := range choices {
		options = append(options, mapof.Any{"type": "Note", "name": choice, "replies": mapof.Any{"type": "Collection", "totalItems": 3}})
	}

	property := "oneOf"

	if multiple {
		property = "anyOf"
	}

	return streams.NewDocument(mapof.Any{
		"type":    "Question",
		"content": "<p>Tea or coffee?</p>",
		"to":      []any{"https://remote.example/@bob"},
		"endTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		property:  options,
	})
}

// editPoll returns the poll an edit carries
func editPoll(t *testing.T, multiple bool, choices ...string) model.StreamPoll {
	poll, err := model.NewStreamPoll(choices, 3600, multiple, false, time.Now())
	require.NoError(t, err)
	return poll
}

// TestCheckDirectPollEdit_Note confirms a message without a poll is edited freely, and one cannot be added
func TestCheckDirectPollEdit_Note(t *testing.T) {

	note := streams.NewDocument(mapof.Any{"type": "Note", "content": "<p>hi</p>"})

	require.NoError(t, checkDirectPollEdit(note, model.StreamPoll{}, time.Now()))

	err := checkDirectPollEdit(note, editPoll(t, false, "Tea", "Coffee"), time.Now())
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
}

// TestCheckDirectPollEdit_SameChoicesKeepThePoll confirms an edit that sends the same choices keeps the
// poll, as Mastodon clients resend it with every edit
func TestCheckDirectPollEdit_SameChoicesKeepThePoll(t *testing.T) {

	require.NoError(t, checkDirectPollEdit(directQuestion(false, "Tea", "Coffee"), editPoll(t, false, "Tea", "Coffee"), time.Now()))
	require.NoError(t, checkDirectPollEdit(directQuestion(true, "Tea", "Coffee"), editPoll(t, true, "Tea", "Coffee"), time.Now()))
}

// TestCheckDirectPollEdit_RefusesRemovingOrChanging confirms the edits that would start the poll over
// are refused with a 422 the app shows, rather than done halfway
func TestCheckDirectPollEdit_RefusesRemovingOrChanging(t *testing.T) {

	question := directQuestion(false, "Tea", "Coffee")

	for name, poll := range map[string]model.StreamPoll{
		"removed":          {},
		"different choice": editPoll(t, false, "Tea", "Juice"),
		"another choice":   editPoll(t, false, "Tea", "Coffee", "Juice"),
		"now multiple":     editPoll(t, true, "Tea", "Coffee"),
	} {
		err := checkDirectPollEdit(question, poll, time.Now())
		require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err), name)
	}
}

// TestDirectSourceText confirms a direct message's HTML reads back as the text it was written as
func TestDirectSourceText(t *testing.T) {

	require.Equal(t, "hello\nthere\n\nsecond & last", directSourceText("<p>hello<br>there</p><p>second &amp; last</p>"))
	require.Equal(t, "@bob@remote.example hi", directSourceText(`<p><span class="h-card"><a href="https://remote.example/@bob" class="u-url mention">@bob@remote.example</a></span> hi</p>`))
	require.Equal(t, "", directSourceText(""))
}
