package mastodon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Polls are served by Emissary's own routes rather than through toot: toot v0.11.0 declares
// GetPoll and PostPoll_Votes as returning a LIST of polls, which toot-echo would send as a JSON
// array, while Mastodon returns one Poll object.  The routes below keep toot-echo's pipeline (CORS
// first, Bearer token through the same Authorizer, scope check, JSON answer) and nothing else.
//
// A poll's ID is its Stream's hex ID for a local poll, and model.EncodeRemoteStatusID of the
// Question's URL for a remote one, so the ID alone says where to look.

// pollMaxBody bounds a vote's request body: four choices need a few bytes
const pollMaxBody = 4096

// GetPollHandler answers GET /api/v1/polls/:id
// https://docs.joinmastodon.org/methods/polls/#get
func GetPollHandler(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetPollHandler"

	return func(ctx echo.Context) error {

		ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")

		// RULE: Mastodon serves a public poll without a token, so a token is read only when sent
		auth, err := optionalPollAuthorization(serverFactory, ctx.Request(), "read", "read:statuses")

		if err != nil {
			return derp.Wrap(err, location, "Authorizing request")
		}

		factory, session, cancel, err := statusSession(serverFactory, ctx.Request().Host, location)

		if err != nil {
			return err
		}

		defer cancel()

		poll, err := loadPoll(factory, session, auth, ctx.Param("id"), location)

		if err != nil {
			return err
		}

		return ctx.JSON(http.StatusOK, poll)
	}
}

// PostPollVotesHandler answers POST /api/v1/polls/:id/votes
// https://docs.joinmastodon.org/methods/polls/#vote
func PostPollVotesHandler(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.PostPollVotesHandler"

	return func(ctx echo.Context) error {

		ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")

		auth, err := optionalPollAuthorization(serverFactory, ctx.Request(), "write", "write:statuses")

		if err != nil {
			return derp.Wrap(err, location, "Authorizing request")
		}

		// RULE: Voting needs an account
		if auth.UserID.IsZero() {
			return derp.Unauthorized(location, "The access token is invalid")
		}

		choices, err := readPollChoices(ctx.Request())

		if err != nil {
			return derp.Wrap(err, location, "Reading choices")
		}

		factory, err := serverFactory.ByHostname(ctx.Request().Host)

		if err != nil {
			return derp.Wrap(err, location, "Unrecognized Domain")
		}

		// RULE: The ballot, the vote's delivery, and the queued Update commit together or not at all,
		// and the tasks are published only after the commit (postcommit)
		result, err := factory.WithTransaction(ctx.Request().Context(), func(session data.Session) (any, error) {
			return votePoll(factory, session, auth, ctx.Param("id"), choices, location)
		})

		if err != nil {
			return err
		}

		return ctx.JSON(http.StatusOK, result)
	}
}

// optionalPollAuthorization reads the Bearer token when the request carries one, and requires one
// of the named scopes (or a parent scope).  A request with no token gets an empty Authorization.
func optionalPollAuthorization(serverFactory *server.Factory, request *http.Request, scopes ...string) (model.Authorization, error) {

	const location = "handler.mastodon.optionalPollAuthorization"

	if strings.TrimSpace(request.Header.Get("Authorization")) == "" {
		return model.Authorization{}, nil
	}

	auth, err := Authorizer(serverFactory)(request)

	if err != nil {
		return model.Authorization{}, err
	}

	for _, granted := range auth.Scopes() {
		if slices.Contains(scopes, granted) {
			return auth, nil
		}
	}

	return model.Authorization{}, derp.Forbidden(location, "This action is outside the authorized scopes")
}

// readPollChoices reads `choices` from a JSON body (`{"choices":[0,2]}`, where a choice may also be
// a numeric string) or a form body (`choices[]=0&choices[]=2`), as Mastodon clients send either
func readPollChoices(request *http.Request) ([]int, error) {

	const location = "handler.mastodon.readPollChoices"

	body, err := io.ReadAll(io.LimitReader(request.Body, pollMaxBody))

	if err != nil {
		return nil, derp.BadRequest(location, "Unable to read request body", err)
	}

	contentType, _, _ := strings.Cut(request.Header.Get("Content-Type"), ";")
	values := make([]string, 0, 4)

	if strings.TrimSpace(contentType) == "application/json" {

		var payload struct {
			Choices []json.RawMessage `json:"choices"`
		}

		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, derp.BadRequest(location, "Invalid JSON body")
		}

		for _, raw := range payload.Choices {
			values = append(values, strings.Trim(string(raw), `" `))
		}

	} else {

		form, err := url.ParseQuery(string(body))

		if err != nil {
			return nil, derp.BadRequest(location, "Invalid form body")
		}

		// Query parameters count too, as they do for every other Mastodon write
		for key, list := range request.URL.Query() {
			form[key] = append(form[key], list...)
		}

		for key, list := range form {
			if key == "choices" || key == "choices[]" || strings.HasPrefix(key, "choices[") {
				values = append(values, list...)
			}
		}
	}

	result := make([]int, 0, len(values))

	for _, value := range values {

		choice, err := strconv.Atoi(strings.TrimSpace(value))

		if err != nil {
			return nil, derp.BadRequest(location, "Choices must be option indexes", derp.WithCode(http.StatusUnprocessableEntity))
		}

		result = append(result, choice)
	}

	slices.Sort(result)
	return result, nil
}

// loadPoll returns one poll as the caller may see it
func loadPoll(factory *service.Factory, session data.Session, auth model.Authorization, pollID string, location string) (object.Poll, error) {

	if questionURL, ok := model.DecodeRemoteStatusID(pollID); ok {
		return loadRemotePoll(factory, session, auth, questionURL, location)
	}

	stream, err := loadPollStream(factory, session, auth, pollID, location)

	if err != nil {
		return object.Poll{}, err
	}

	return factory.Poll().View(session, &stream, auth.UserID).Toot(pollID), nil
}

// loadPollStream loads the local Stream behind a poll ID, when the caller may view it
func loadPollStream(factory *service.Factory, session data.Session, auth model.Authorization, pollID string, location string) (model.Stream, error) {

	stream := model.NewStream()
	streamID, err := primitive.ObjectIDFromHex(pollID)

	if err != nil {
		return stream, errNoSuch(location, "Poll")
	}

	if err := factory.Stream().LoadByID(session, streamID, &stream); err != nil {

		if derp.IsNotFound(err) {
			return stream, errNoSuch(location, "Poll")
		}

		return stream, derp.Wrap(err, location, "Loading poll", pollID)
	}

	// RULE: A poll the caller may not see is answered as if it did not exist
	if stream.Poll.IsEmpty() || (userCanStream(factory, session, &auth, &stream, "view") != nil) {
		return stream, errNoSuch(location, "Poll")
	}

	return stream, nil
}

// loadRemotePoll returns another server's poll, through the caller's own client so their rules apply
func loadRemotePoll(factory *service.Factory, session data.Session, auth model.Authorization, questionURL string, location string) (object.Poll, error) {

	question, err := loadQuestion(factory, auth, questionURL)

	if err != nil {
		return object.Poll{}, errNoSuch(location, "Poll")
	}

	// RULE: A poll in a direct message is shown only to its author and the people it was sent to.  A
	// cached copy can reach any client, so this is checked here, not left to the fetch.
	if !model.QuestionRecipientsInclude(question, pollViewerURL(factory, auth)) {
		return object.Poll{}, errNoSuch(location, "Poll")
	}

	remote, ok := model.ParseRemotePoll(question)

	if !ok {
		return object.Poll{}, errNoSuch(location, "Poll")
	}

	ballot := factory.Poll().OwnVotes(session, auth.UserID, []string{remote.URL})[remote.URL]
	return remote.Toot(model.EncodeRemoteStatusID(remote.URL), ballot.Choices, time.Now()), nil
}

// loadQuestion loads a remote Question through the caller's client (or the application's, for an
// anonymous caller).  A stale cached copy is fine for display.
func loadQuestion(factory *service.Factory, auth model.Authorization, questionURL string) (streams.Document, error) {

	activityService := factory.ActivityStream()
	client := activityService.AppClient()

	if !auth.UserID.IsZero() {
		client = activityService.UserClient(auth.UserID)
	}

	return client.Load(questionURL, ascache.WithStaleAllowed())
}

// votePoll records the caller's ballot and returns the poll as it now stands
func votePoll(factory *service.Factory, session data.Session, auth model.Authorization, pollID string, choices []int, location string) (object.Poll, error) {

	user := model.NewUser()

	if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
		return object.Poll{}, derp.Wrap(err, location, "Loading user")
	}

	// A remote poll: the vote goes to its author, and the answer is the poll with our choices marked
	if questionURL, ok := model.DecodeRemoteStatusID(pollID); ok {

		// RULE: A vote must count against the current poll, never a week-old cached copy
		question, err := factory.ActivityStream().UserClient(auth.UserID).Load(questionURL)

		if err != nil {
			return object.Poll{}, errNoSuch(location, "Poll")
		}

		if err := factory.Poll().VoteRemote(session, &user, question, choices); err != nil {
			return object.Poll{}, derp.Wrap(err, location, "Voting on remote poll")
		}

		remote, _ := model.ParseRemotePoll(question)
		return remote.Toot(pollID, choices, time.Now()), nil
	}

	stream, err := loadPollStream(factory, session, auth, pollID, location)

	if err != nil {
		return object.Poll{}, err
	}

	if err := factory.Poll().Vote(session, &user, &stream, choices); err != nil {
		return object.Poll{}, derp.Wrap(err, location, "Voting on poll")
	}

	return factory.Poll().View(session, &stream, auth.UserID).Toot(pollID), nil
}

// applyRemotePoll puts a remote post's poll on its Status, when the post is a Question.  The
// caller's own votes are added afterwards, for a whole list at once, by markPolls.
func applyRemotePoll(status *object.Status, document streams.Document) {

	remote, ok := model.ParseRemotePoll(document)

	if !ok {
		return
	}

	poll := remote.Toot(model.EncodeRemoteStatusID(remote.URL), nil, time.Now())
	status.Poll = &poll
}

// applyLocalPoll puts a local Stream's poll on its Status, as someone who has not voted sees it.
// markPolls redraws it for the caller.
func applyLocalPoll(factory *service.Factory, session data.Session, status *object.Status, stream *model.Stream) {

	if stream.Poll.IsEmpty() {
		return
	}

	poll := factory.Poll().View(session, stream, primitive.NilObjectID).Toot(stream.StreamID.Hex())
	status.Poll = &poll
}

// markPolls fills `voted` and `own_votes` on every Status in a list that carries a poll, and shows
// the author their own poll's counts, with one query for the caller's ballots
func markPolls(factory *service.Factory, session data.Session, userID primitive.ObjectID, statuses []object.Status) {

	if userID.IsZero() {
		return
	}

	pollIDs := make([]string, 0)

	for _, status := range statuses {
		if status.Poll != nil {
			pollIDs = append(pollIDs, pollBallotID(status.Poll.ID))
		}
	}

	if len(pollIDs) == 0 {
		return
	}

	ballots := factory.Poll().OwnVotes(session, userID, pollIDs)

	for index := range statuses {

		poll := statuses[index].Poll

		if poll == nil {
			continue
		}

		// A remote poll's counts are the author's server's; only the caller's choices are ours
		if _, remote := model.DecodeRemoteStatusID(poll.ID); remote {
			ballot := ballots[pollBallotID(poll.ID)]
			poll.Voted = len(ballot.Choices) > 0
			poll.OwnVotes = append(make([]int, 0, len(ballot.Choices)), ballot.Choices...)
			continue
		}

		// A local poll is redrawn for the caller, who may be its author (and so see hidden counts)
		stream := model.NewStream()

		if streamID, err := primitive.ObjectIDFromHex(poll.ID); err == nil {
			if err := factory.Stream().LoadByID(session, streamID, &stream); err == nil && stream.Poll.NotEmpty() {
				ballot := ballots[poll.ID]
				redrawn := model.NewPollView(&stream, factory.Poll().Tally(session, &stream), userID, ballot.Choices, time.Now()).Toot(poll.ID)
				statuses[index].Poll = &redrawn
			}
		}
	}
}

// pollBallotID turns a poll's API ID into the ID its ballots are stored under: a local poll's
// Stream hex ID as it is, and a remote poll's Question URL
func pollBallotID(pollID string) string {

	if questionURL, ok := model.DecodeRemoteStatusID(pollID); ok {
		return questionURL
	}

	return pollID
}

// pollViewerURL returns the caller's actor URL, or "" for a caller who is not signed in
func pollViewerURL(factory *service.Factory, auth model.Authorization) string {

	if auth.UserID.IsZero() {
		return ""
	}

	return factory.Locator().UserURL(auth.UserID)
}
