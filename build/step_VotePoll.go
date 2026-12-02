package build

import (
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/tools/formdata"
	"github.com/benpate/derp"
)

// StepVotePoll is a Step that records the signed-in User's ballot on the Stream's poll.
type StepVotePoll step.VotePoll

// Get does nothing, so the action's next step can draw the poll.  Implements the Step interface.
func (s StepVotePoll) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post reads every "choice" value (an option's index) from the request body and casts the signed-in
// User's ballot through the Poll service, which applies Mastodon's rules: the poll is open, the voter
// is not its author, each User votes once, and a single-choice poll takes one choice.  A refused
// ballot stops the pipeline with an inline message.  Only a signed-in User can vote, because a vote
// must come from an ActivityPub actor; a guest Identity is not one.
func (s StepVotePoll) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepVotePoll.Post"

	streamBuilder, ok := builder.(Stream)

	if !ok {
		return Halt().WithError(derp.Internal(location, "vote-poll can only be used on a Stream"))
	}

	if !builder.IsAuthenticated() {
		return Halt().WithError(WrapInlineError(builder.response(), derp.Validation("Sign in to vote")))
	}

	// RULE: Only someone who may see the post may vote on its poll.  The poll action itself is open
	// to everyone, so this is checked against the post's own view action.
	if !streamBuilder.UserCan("view") {
		return Halt().WithError(derp.Forbidden(location, "You cannot vote on this poll"))
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	choices := make([]int, 0, len(values["choice"]))

	for _, value := range values["choice"] {

		choice, err := strconv.Atoi(strings.TrimSpace(value))

		if err != nil {
			return Halt().WithError(WrapInlineError(builder.response(), derp.Validation("Unrecognized poll choice")))
		}

		choices = append(choices, choice)
	}

	slices.Sort(choices)

	factory := builder.factory()
	user := model.NewUser()

	if err := factory.User().LoadByID(builder.session(), builder.AuthenticatedID(), &user); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Loading user"))
	}

	if err := factory.Poll().Vote(builder.session(), &user, streamBuilder._stream, choices); err != nil {

		if derp.IsClientError(err) {
			return Halt().WithError(WrapInlineError(builder.response(), derp.Validation(derp.RootMessage(err))))
		}

		return Halt().WithError(derp.Wrap(err, location, "Recording vote"))
	}

	return Continue()
}
