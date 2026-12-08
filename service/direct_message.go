package service

import (
	"html"
	"regexp"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"

	"github.com/EmissarySocial/emissary/model"
)

// NewDirectActivity builds the Create activity for a direct or group message: a Note whose only audience
// is its recipients, with no Public and no followers collection in its addressing.  `tags` are the
// Mention tags already written as JSON-LD, and `signals` are the author's consent signals (FEP-268d,
// FEP-5e53), all of them on the Note and xRobotsTag and SPC repeated on the Create.  Nil signals add
// nothing.  The Mastodon API and the web conversation view both send through it, so a message is
// addressed the same way whichever one wrote it.
func NewDirectActivity(actorURL string, contentHTML string, spoilerText string, inReplyTo string, tags []any, recipients []string, signals mapof.Any) streams.Document {

	to := make([]any, 0, len(recipients))

	for _, recipient := range recipients {
		to = append(to, recipient)
	}

	note := mapof.Any{
		vocab.PropertyType:         vocab.ObjectTypeNote,
		vocab.PropertyAttributedTo: actorURL,
		vocab.PropertyContent:      contentHTML,
		vocab.PropertyPublished:    time.Now().UTC().Format(time.RFC3339),
		vocab.PropertyTo:           to,
		vocab.PropertyTag:          tags,
	}

	if inReplyTo != "" {
		note[vocab.PropertyInReplyTo] = inReplyTo
	}

	// Mastodon shows "summary" as the content warning, and reads its own "sensitive" extension
	if spoilerText != "" {
		note[vocab.PropertySummary] = spoilerText
		note[propertySensitive] = true
	}

	model.ApplyConsentSignals(note, signals)

	activity := mapof.Any{
		vocab.PropertyType:   vocab.ActivityTypeCreate,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyTo:     to,
		vocab.PropertyObject: note,
	}

	model.ApplyConsentSignals(activity, model.ActivityConsentSignals(signals))

	return streams.NewDocument(activity)
}

var (
	directSourceBreak     = regexp.MustCompile(`(?i)<br\s*/?>`)
	directSourceParagraph = regexp.MustCompile(`(?i)</p>\s*<p[^>]*>`)
)

// DirectSourceText turns a direct message's HTML back into the plain text it was written as: a
// paragraph break becomes a blank line and a line break a newline.  The message keeps no copy of
// what was typed, so this is the nearest source there is.  It fills the edit form in the Mastodon
// API's status source and in the web conversation view.
func DirectSourceText(contentHTML string) string {
	text := directSourceParagraph.ReplaceAllString(contentHTML, "\n\n")
	text = directSourceBreak.ReplaceAllString(text, "\n")
	return strings.TrimSpace(html.UnescapeString(convert.SanitizeText(text)))
}
