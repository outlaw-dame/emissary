package build

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/tools/formdata"
	"github.com/benpate/derp"
)

// StepEditPoll is a Step that reads a poll from a posted form onto a Stream that does not have one.
type StepEditPoll step.EditPoll

// Get renders nothing: the form that posts the poll draws its own fields.  Implements the Step interface.
func (s StepEditPoll) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post reads the poll from the request body: up to model.PollMaxOptions "poll-option" values (blank
// ones are skipped, so a form can draw four inputs), "poll-expires-in" in seconds, and the checkboxes
// "poll-multiple" and "poll-hide-totals".  A form with no option leaves the Stream without a poll.
// The same rules as the Mastodon API apply (model.NewStreamPoll), and a refused poll stops the
// pipeline with an inline message before anything is saved.
//
// RULE: A Stream that already has a poll keeps it.  Changing a poll's choices resets its votes, and
// only the Mastodon API's edit does that, so a web edit can never wipe votes by accident.
func (s StepEditPoll) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepEditPoll.Post"

	streamBuilder, ok := builder.(Stream)

	if !ok {
		return Halt().WithError(derp.Internal(location, "edit-poll can only be used on a Stream"))
	}

	stream := streamBuilder._stream

	if stream.Poll.NotEmpty() {
		return Continue()
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	options := make([]string, 0, model.PollMaxOptions)

	for _, option := range values["poll-option"] {
		if option = strings.TrimSpace(option); option != "" {
			options = append(options, option)
		}
	}

	if len(options) == 0 {
		return Continue()
	}

	expiresIn, err := strconv.Atoi(strings.TrimSpace(values.Get("poll-expires-in")))

	if err != nil {
		expiresIn = 24 * 60 * 60 // A form that sends no length gets Mastodon's default of one day
	}

	poll, err := model.NewStreamPoll(options, expiresIn, values.Get("poll-multiple") == "true", values.Get("poll-hide-totals") == "true", time.Now())

	if err != nil {
		return Halt().WithError(WrapInlineError(builder.response(), derp.Validation(derp.RootMessage(err), derp.WithCode(http.StatusUnprocessableEntity))))
	}

	stream.Poll = poll
	return Continue()
}
