package build

import (
	"io"
	"net/url"
	"text/template"

	"github.com/benpate/derp"
)

// maxBookmarkURLLength bounds the URL a bookmark may store, as a browser or proxy would
const maxBookmarkURLLength = 2048

// StepSetBookmark is a Step that saves or removes the signed-in User's private bookmark on a post.
type StepSetBookmark struct {
	URL   *template.Template
	Value *template.Template
}

// Get renders this step during a GET request.  A bookmark is never changed by a GET.
func (step StepSetBookmark) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post saves ("true") or removes ("false") the signed-in User's bookmark on the post at the URL.
func (step StepSetBookmark) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepSetBookmark.Post"

	// RULE: A bookmark belongs to a signed-in User
	if !builder.IsAuthenticated() {
		return Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
	}

	postURL := executeTemplate(step.URL, builder)

	if !isBookmarkableURL(postURL) {
		return Halt().WithError(derp.BadRequest(location, "A bookmark needs the http or https URL of a post"))
	}

	// RULE: The value is checked before the database is touched, so a malformed request changes nothing
	value := executeTemplate(step.Value, builder)

	if (value != "true") && (value != "false") {
		return Halt().WithError(derp.BadRequest(location, "A bookmark's value must be true or false"))
	}

	bookmarkService := builder.factory().Bookmark()

	if value == "true" {
		if err := bookmarkService.Set(builder.session(), builder.AuthenticatedID(), postURL); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Saving bookmark"))
		}
		return Continue()
	}

	if err := bookmarkService.Unset(builder.session(), builder.AuthenticatedID(), postURL); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Removing bookmark"))
	}

	return Continue()
}

// isBookmarkableURL returns TRUE for an absolute http or https URL of a reasonable length.  The URL is only
// ever stored for the User who saved it and matched against their own feed, but it is shown back to them as
// a link, so nothing but a web address is kept.
func isBookmarkableURL(value string) bool {

	if (value == "") || (len(value) > maxBookmarkURLLength) {
		return false
	}

	parsed, err := url.Parse(value)

	if err != nil {
		return false
	}

	return ((parsed.Scheme == "http") || (parsed.Scheme == "https")) && (parsed.Host != "")
}
