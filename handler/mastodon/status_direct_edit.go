package mastodon

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
)

// putDirectStatus edits one of the caller's own direct or group messages.  It keeps the message's
// recipients exactly as they were sent, as Mastodon does for a direct-visibility status: the edit is
// sent as an Update to the same `to` and `cc`, and new @mentions in the text add no one.
func putDirectStatus(factory *service.Factory, session data.Session, auth model.Authorization, objectURL string, transaction txn.PutStatus, poll model.StreamPoll) (object.Status, error) {

	const location = "handler.mastodon.putDirectStatus"

	// RULE: Media attaches to Streams only, as in postDirectStatus
	if len(transaction.MediaIDs) > 0 {
		return object.Status{}, derp.BadRequest(location, "Media in direct messages is not supported yet", derp.WithCode(http.StatusUnprocessableEntity))
	}

	// RULE: Only the message's author may edit it.  LoadOwnedByURL matches the URL's owner and the
	// stored Object's owner against the token's User, so anyone else's message is not found.
	message := model.NewObject()

	if err := factory.Object().LoadOwnedByURL(session, auth.UserID, objectURL, &message); err != nil {
		return object.Status{}, derp.Wrap(err, location, "Loading direct message")
	}

	document := streams.NewDocument(message.Value)

	if err := checkDirectPollEdit(document, poll, time.Now()); err != nil {
		return object.Status{}, err
	}

	if (strings.TrimSpace(transaction.Status) == "") && poll.IsEmpty() {
		return object.Status{}, derp.BadRequest(location, "Text can't be blank", derp.WithCode(http.StatusUnprocessableEntity))
	}

	// The text is rendered as a new direct message's is, and its @mentions are linked from the tags the
	// message was sent with, which the edit keeps
	content := factory.Content().New(model.ContentFormatText, transaction.Status)
	contentHTML := markMentionLinks(content.HTML, mentionsForDocument(document))
	edit := service.NewDirectNoteEdit(contentHTML, transaction.SpoilerText, time.Now())

	if _, err := factory.Object().EditAddressed(session, &message, edit); err != nil {
		return object.Status{}, derp.Wrap(err, location, "Editing direct message")
	}

	user := model.NewUser()

	if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
		return object.Status{}, derp.Wrap(err, location, "Loading user")
	}

	status := documentToStatus(streams.NewDocument(message.Value), user.Toot(factory.Host()))
	status.Visibility = "direct"

	return status, nil
}

// checkDirectPollEdit refuses an edit that would add, remove, or change the poll in a direct message.
// The same choices keep the poll, its votes, and its end date, as PutStatus does for a public post.
// Starting a direct message's poll over is not supported yet, so it is refused rather than half done.
func checkDirectPollEdit(document streams.Document, poll model.StreamPoll, now time.Time) error {

	const location = "handler.mastodon.checkDirectPollEdit"

	stored, isPoll := model.ParseRemotePoll(document)

	switch {

	case !isPoll && poll.IsEmpty():
		return nil

	case !isPoll:
		return derp.BadRequest(location, "A poll cannot be added to a direct message by editing it", derp.WithCode(http.StatusUnprocessableEntity))

	case poll.IsEmpty():
		return derp.BadRequest(location, "The poll in a direct message cannot be removed by editing it", derp.WithCode(http.StatusUnprocessableEntity))

	case !stored.StreamPoll(false, now).SameChoices(poll):
		return derp.BadRequest(location, "The choices of a poll in a direct message cannot be changed by editing it", derp.WithCode(http.StatusUnprocessableEntity))
	}

	return nil
}

// directStatusSource returns the source of one of the caller's own direct messages, for editing it
func directStatusSource(factory *service.Factory, session data.Session, auth model.Authorization, statusID string, objectURL string) (object.StatusSource, error) {

	const location = "handler.mastodon.directStatusSource"

	message := model.NewObject()

	if err := factory.Object().LoadOwnedByURL(session, auth.UserID, objectURL, &message); err != nil {
		return object.StatusSource{}, derp.Wrap(err, location, "Loading direct message")
	}

	document := streams.NewDocument(message.Value)

	return object.StatusSource{
		ID:          statusID,
		Text:        directSourceText(document.Content()),
		SpoilerText: document.Summary(),
	}, nil
}

var (
	directSourceBreak     = regexp.MustCompile(`(?i)<br\s*/?>`)
	directSourceParagraph = regexp.MustCompile(`(?i)</p>\s*<p[^>]*>`)
)

// directSourceText turns a direct message's HTML back into the plain text it was written as: a
// paragraph break becomes a blank line and a line break a newline.  The message keeps no copy of
// what was typed, so this is the nearest source there is.
func directSourceText(contentHTML string) string {
	text := directSourceParagraph.ReplaceAllString(contentHTML, "\n\n")
	text = directSourceBreak.ReplaceAllString(text, "\n")
	return strings.TrimSpace(html.UnescapeString(convert.SanitizeText(text)))
}
