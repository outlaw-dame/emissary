package service

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Task names for polls.  The consumer dispatches on these, so renaming one strands any task already
// queued under the old name.
const (
	// TaskPollUpdate federates an Update of a local poll's Question with its new counts (args: streamId)
	TaskPollUpdate = "Poll-Update"

	// TaskPollClose closes a poll when it ends, and tells its author and local voters (args: streamId
	// and endDate for a local poll; pollUrl for a remote one)
	TaskPollClose = "Poll-Close"
)

// pollUpdateDelay is how long a new vote waits before its Update is federated.  Every vote in that
// window rides on one Update, because the task's signature drops the duplicates (Mastodon also
// coalesces its updates rather than sending one per vote).
const pollUpdateDelay = 60

// pollVotesCollection is the name of the collection that holds every ballot
const pollVotesCollection = "PollVote"

// Poll records votes on polls, local and remote, and closes polls when they end.  A poll itself is
// part of its Stream (model.StreamPoll); its ballots are in the PollVote collection.  See AGENTS.md.
type Poll struct {
	activityService     *ActivityStream
	followingService    *Following
	identityService     *Identity
	locatorService      *Locator
	notificationService *Notification
	objectService       *Object
	outbox2Service      *Outbox2
	streamService       *Stream
	userService         *User
	queue               *queue.Queue
	hostname            string

	// The three things a poll Update needs from other services, as functions so a test can see them
	streamJSONLD  func(data.Session, *model.Stream) mapof.Any  // The Stream's object, as it federates
	cacheDocument func(streams.Document) error                 // Saves our own object to the ActivityStream cache
	sendTransient func(data.Session, mapof.Any) error          // Delivers an activity to its addressees, post-commit, with no outbox record
	remoteVoters  func(data.Session, string) ([]string, error) // The remote actors who voted on a poll

	// The two ballot writes every vote makes, as functions so a test can stand in for the database
	loadBallot   func(data.Session, string, string, *model.PollVote) error // Loads one voter's ballot on one poll
	insertBallot func(data.Session, *model.PollVote) (bool, error)         // Inserts a whole ballot, FALSE when the voter has one
}

// NewPoll returns a fully initialized Poll service
func NewPoll() Poll {
	return Poll{}
}

// Refresh updates any stateful data that is cached inside this service.
func (service *Poll) Refresh(factory *Factory) {
	service.activityService = factory.ActivityStream()
	service.followingService = factory.Following()
	service.identityService = factory.Identity()
	service.locatorService = factory.Locator()
	service.notificationService = factory.Notification()
	service.objectService = factory.Object()
	service.outbox2Service = factory.Outbox2()
	service.streamService = factory.Stream()
	service.userService = factory.User()
	service.queue = factory.Queue()
	service.hostname = factory.Hostname()

	streamService := factory.Stream()
	activityService := factory.ActivityStream()
	outbox2Service := factory.Outbox2()

	service.streamJSONLD = streamService.JSONLD
	service.cacheDocument = activityService.Save
	service.sendTransient = outbox2Service.Send

	service.loadBallot = func(session data.Session, pollID string, voterURL string, result *model.PollVote) error {
		return queries.PollVoteLoad(session.Context(), session.Collection(pollVotesCollection), pollID, voterURL, result)
	}

	service.insertBallot = func(session data.Session, vote *model.PollVote) (bool, error) {
		return queries.PollVoteInsert(session.Context(), session.Collection(pollVotesCollection), vote)
	}

	service.remoteVoters = func(session data.Session, pollID string) ([]string, error) {
		return queries.PollVoteRemoteVoters(session.Context(), session.Collection(pollVotesCollection), pollID)
	}
}

// Close stops any background processes controlled by this service
func (service *Poll) Close() {
	// Nothing to do here.
}

func (service *Poll) collection(session data.Session) data.Collection {
	return session.Collection(pollVotesCollection)
}

/******************************************
 * Errors
 ******************************************/

// errPollClosed is the 422 Mastodon answers for a vote on an expired poll
func errPollClosed(location string) error {
	return derp.BadRequest(location, "The poll has already ended", derp.WithCode(http.StatusUnprocessableEntity))
}

// errAlreadyVoted is the 422 Mastodon answers for a second ballot
func errAlreadyVoted(location string) error {
	return derp.BadRequest(location, "You have already voted on this poll", derp.WithCode(http.StatusUnprocessableEntity))
}

/******************************************
 * Reading
 ******************************************/

// Tally counts the votes on a local Stream's poll
func (service *Poll) Tally(session data.Session, stream *model.Stream) model.PollTally {

	if stream.Poll.IsEmpty() {
		return model.NewPollTally(0)
	}

	tally, err := queries.PollVoteTally(session.Context(), service.collection(session), stream.StreamID.Hex(), len(stream.Poll.Options))

	if err != nil {
		derp.Report(derp.Wrap(err, "service.Poll.Tally", "Counting votes", stream.StreamID))
	}

	return tally
}

// OwnVotes returns one User's ballots on any of the listed polls (local Stream hex IDs, or remote
// Question URLs), keyed by poll ID
func (service *Poll) OwnVotes(session data.Session, userID primitive.ObjectID, pollIDs []string) map[string]model.PollVote {

	result, err := queries.PollVoteQueryByUser(session.Context(), service.collection(session), userID, pollIDs)

	if err != nil {
		derp.Report(derp.Wrap(err, "service.Poll.OwnVotes", "Loading ballots", userID))
	}

	return result
}

// View returns what one viewer may see of a local Stream's poll
func (service *Poll) View(session data.Session, stream *model.Stream, userID primitive.ObjectID) model.PollView {

	ballot := model.NewPollVote()

	if !userID.IsZero() {
		if votes := service.OwnVotes(session, userID, []string{stream.StreamID.Hex()}); len(votes) > 0 {
			ballot = votes[stream.StreamID.Hex()]
		}
	}

	return model.NewPollView(stream, service.Tally(session, stream), userID, ballot.Choices, time.Now())
}

// hasBallot returns TRUE if the voter already has a ballot on the poll.  The unique index is what
// refuses a second ballot; this read only keeps the common case (a second vote, a redelivery) from
// meeting it, because inside a transaction a duplicate-key error aborts the whole transaction.
func (service *Poll) hasBallot(session data.Session, pollID string, voterURL string) (bool, error) {

	ballot := model.NewPollVote()

	if err := service.loadBallot(session, pollID, voterURL, &ballot); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, "service.Poll.hasBallot", "Loading ballot", pollID)
	}

	return true, nil
}

/******************************************
 * Voting on local polls
 ******************************************/

// Vote records a local User's ballot on a local Stream's poll, and schedules the Update that
// federates the new counts.  Mastodon's rules: the poll must be open, the author cannot vote (they
// count as having voted), and each User votes once, with every choice in one ballot.
func (service *Poll) Vote(session data.Session, user *model.User, stream *model.Stream, choices []int) error {

	const location = "service.Poll.Vote"

	if stream.Poll.IsEmpty() {
		return derp.NotFound(location, "This post has no poll", stream.StreamID)
	}

	if stream.Poll.IsExpired(time.Now()) {
		return errPollClosed(location)
	}

	// RULE: A draft, or a post taken down, takes no votes.  Whether this User may see the post is the
	// caller's check (the Mastodon API's view gate, the web step's UserCan), as it is for every read.
	if !stream.IsPublished() {
		return derp.NotFound(location, "This post has no poll", stream.StreamID)
	}

	if stream.IsAuthor(user.UserID) {
		return errAlreadyVoted(location)
	}

	if err := stream.Poll.ValidateChoices(choices); err != nil {
		return derp.Wrap(err, location, "Invalid choices", derp.WithCode(http.StatusUnprocessableEntity))
	}

	if voted, err := service.hasBallot(session, stream.StreamID.Hex(), user.ActivityPubURL()); err != nil {
		return derp.Wrap(err, location, "Checking ballot", stream.StreamID)
	} else if voted {
		return errAlreadyVoted(location)
	}

	vote := model.NewPollVote()
	vote.PollID = stream.StreamID.Hex()
	vote.StreamID = stream.StreamID
	vote.VoterURL = user.ActivityPubURL()
	vote.UserID = user.UserID
	vote.Choices = choices
	vote.CreateDate = time.Now().Unix()

	inserted, err := service.insertBallot(session, &vote)

	if err != nil {
		return derp.Wrap(err, location, "Saving ballot", stream.StreamID)
	}

	if !inserted {
		return errAlreadyVoted(location)
	}

	service.scheduleUpdate(session, stream.StreamID)
	return nil
}

// ReceiveVote handles an inbound Create whose object is a vote on one of this User's polls, and
// reports TRUE when it consumed the activity.  A consumed vote must not continue down the inbox: it
// is addressed only to the author, so the inbox would otherwise file it as a direct message and
// notify the author of a "reply" from every voter.
//
// The poll is a public Stream's, or one sent in a direct message (a Question stored as one of the
// author's Objects), whose voters must be among the people it was sent to.
//
// A vote that fails a check is consumed and dropped without an error, as Mastodon drops it, so the
// sender does not retry: one from someone other than its signer, from someone the poll was not sent
// to, on a closed poll, by the author, naming no option, or a second ballot on a single-choice poll.
func (service *Poll) ReceiveVote(session data.Session, user *model.User, activity streams.Document) (bool, error) {

	const location = "service.Poll.ReceiveVote"

	if activity.Type() != vocab.ActivityTypeCreate {
		return false, nil
	}

	object := activity.Object()

	// A vote arrives embedded, as Mastodon sends it.  A bare link is never loaded here: every
	// hannibal getter on a string fetches it, which would cost a request on every linked Create.
	if object.IsString() || !model.IsPollVote(object) {
		return false, nil
	}

	// Only a vote on one of our own polls is ours to handle
	target, found, err := service.loadVoteTarget(session, object.InReplyTo().ID())

	if err != nil {
		return false, derp.Wrap(err, location, "Loading poll", object.InReplyTo().ID())
	}

	if !found {
		return false, nil
	}

	choice, reason := validateVote(target, user, activity, object, time.Now())

	// RULE: A Stream's poll takes votes only from someone who may see the Stream: anyone for a public
	// post, and for a Circle-only post the actors its sharing names, as Outbox.Deliver decides who
	// receives it in the first place
	if (reason == "") && !target.StreamID.IsZero() && !service.identityService.HasPermissions(session, model.FollowerMethodActivityPub, activity.ActorID(), target.Permissions) {
		reason = "voter may not view this post"
	}

	if reason != "" {
		log.Debug().Str("location", location).Str("poll", target.PollID).Str("actor", activity.ActorID()).Msg("Dropping vote: " + reason)
		return true, nil
	}

	vote := model.NewPollVote()
	vote.PollID = target.PollID
	vote.StreamID = target.StreamID
	vote.VoterURL = activity.ActorID()
	vote.Choices = []int{choice}
	vote.CreateDate = time.Now().Unix()

	var changed bool

	if target.Poll.Multiple {
		changed, err = queries.PollVoteAddChoice(session.Context(), service.collection(session), &vote, choice)
	} else if voted, loadErr := service.hasBallot(session, vote.PollID, vote.VoterURL); loadErr != nil {
		err = loadErr
	} else if !voted {

		changed, err = service.insertBallot(session, &vote)

		// RULE: Another server recorded this voter's ballot a moment ago.  Inside the inbox's
		// transaction that duplicate key has already aborted the transaction, so answering success
		// would fail at the commit with a 500 and a retry; the answer is "already voted" (422).
		if (err == nil) && !changed {
			return true, errAlreadyVoted(location)
		}
	}

	if err != nil {
		return true, derp.Wrap(err, location, "Saving remote ballot", target.PollID)
	}

	if changed {
		if target.StreamID.IsZero() {
			service.scheduleObjectUpdate(session, target.PollID)
		} else {
			service.scheduleUpdate(session, target.StreamID)
		}
	}

	return true, nil
}

// voteTarget is a local poll that a vote names: a Stream's, or one in a direct message
type voteTarget struct {
	PollID       string             // What its ballots are stored under: the Stream's hex ID, or the Object's URL
	StreamID     primitive.ObjectID // The Stream that holds it, or zero for a poll in a direct message
	OwnerID      primitive.ObjectID // The local User who wrote it
	Poll         model.StreamPoll   // Its choices and dates
	Participants []string           // Who may vote on a poll in a direct message.  Nil for a Stream's poll.
	Unpublished  bool               // TRUE for a Stream that is not published (a draft, or one taken down)
	Permissions  model.Permissions  // Who may view the Stream (its defaultAllow).  Empty for a poll in a direct message.
}

// loadVoteTarget finds the local poll a URL names, and reports FALSE when it names none
func (service *Poll) loadVoteTarget(session data.Session, pollURL string) (voteTarget, bool, error) {

	stream := model.NewStream()

	if err := service.streamService.LoadByURL(session, pollURL, &stream); err == nil {

		if stream.Poll.IsEmpty() {
			return voteTarget{}, false, nil
		}

		return voteTarget{
			PollID:      stream.StreamID.Hex(),
			StreamID:    stream.StreamID,
			OwnerID:     stream.AttributedTo.UserID,
			Poll:        stream.Poll,
			Unpublished: !stream.IsPublished(),
			Permissions: stream.DefaultAllow,
		}, true, nil

	} else if !derp.IsNotFound(err) {
		return voteTarget{}, false, err
	}

	object, poll, found, err := service.loadDirectPoll(session, pollURL)

	if err != nil || !found {
		return voteTarget{}, false, err
	}

	return voteTarget{
		PollID:       pollURL,
		OwnerID:      object.UserID,
		Poll:         poll,
		Participants: object.Permissions,
	}, true, nil
}

// validateVote checks an inbound vote on a local poll, and returns the chosen option, or the reason
// the vote is refused.  The activity's signature was verified by the inbox before this runs, so
// activity.ActorID() is who actually sent it.
func validateVote(target voteTarget, user *model.User, activity streams.Document, object streams.Document, now time.Time) (int, string) {

	voterURL := activity.ActorID()

	// RULE: A vote reaches the poll's author, so it must arrive in the author's own inbox
	if target.OwnerID.IsZero() || (target.OwnerID != user.UserID) {
		return -1, "poll belongs to another User"
	}

	// RULE: The voter is whoever signed the activity, and the vote must say it is theirs
	if object.AttributedTo().ID() != voterURL {
		return -1, "vote is not attributed to its signer"
	}

	// RULE: The vote's own ID belongs to the voter's server (Mastodon's invalid_origin? check)
	if !sameOrigin(object.ID(), voterURL) {
		return -1, "vote ID is not on the voter's server"
	}

	if voterURL == user.ActivityPubURL() {
		return -1, "the author cannot vote on their own poll"
	}

	// RULE: A poll in a direct message takes votes only from the people it was sent to
	if (target.Participants != nil) && !slices.Contains(target.Participants, voterURL) {
		return -1, "voter is not in the conversation"
	}

	// RULE: A draft, or a post taken down, takes no votes
	if target.Unpublished {
		return -1, "poll is not published"
	}

	if target.Poll.IsExpired(now) {
		return -1, "poll has ended"
	}

	choice, ok := target.Poll.OptionIndex(object.Name())

	if !ok {
		return -1, "vote names no option of this poll"
	}

	return choice, ""
}

// sameOrigin returns TRUE if two URLs share a scheme and host
func sameOrigin(a string, b string) bool {

	first, err := url.Parse(a)

	if err != nil || first.Host == "" {
		return false
	}

	second, err := url.Parse(b)

	if err != nil || second.Host == "" {
		return false
	}

	return (first.Scheme == second.Scheme) && (first.Host == second.Host)
}

/******************************************
 * Voting on remote polls
 ******************************************/

// VoteRemote sends a local User's ballot on another server's poll: one Create of a Note per choice,
// addressed to the poll's author alone, as Mastodon sends them.  The ballot is kept here too, so the
// Mastodon API can answer `voted` and `own_votes`, and so the User hears when the poll closes.
func (service *Poll) VoteRemote(session data.Session, user *model.User, question streams.Document, choices []int) error {

	const location = "service.Poll.VoteRemote"

	// RULE: A poll on this server is voted on here, never through the network.  A local Stream's poll
	// takes the local path, so its ballot is kept under the Stream's ID, where its tally reads it.
	stream := model.NewStream()

	if err := service.streamService.LoadByURL(session, question.ID(), &stream); err == nil {
		if stream.Poll.NotEmpty() {
			return service.Vote(session, user, &stream, choices)
		}
	} else if !derp.IsNotFound(err) {
		return derp.Wrap(err, location, "Checking for a local poll", question.ID())
	}

	poll, ok := model.ParseRemotePoll(question)

	if !ok {
		return derp.NotFound(location, "Document is not a poll", question.ID())
	}

	if poll.IsExpired(time.Now()) {
		return errPollClosed(location)
	}

	// RULE: A poll in a direct message takes votes only from the people it was sent to, and a
	// followers-only poll only from its author's followers
	if !service.CanSeeQuestion(session, user.UserID, question) {
		return derp.NotFound(location, "Poll not found", question.ID())
	}

	authorURL := question.AttributedTo().ID()

	if authorURL == "" {
		return derp.BadRequest(location, "Poll has no author to send the vote to", question.ID())
	}

	if authorURL == user.ActivityPubURL() {
		return errAlreadyVoted(location)
	}

	// The same rules as a local poll: at least one choice, each one real, and only one when single
	rules := model.StreamPoll{Options: poll.Options, Multiple: poll.Multiple}

	if err := rules.ValidateChoices(choices); err != nil {
		return derp.Wrap(err, location, "Invalid choices", derp.WithCode(http.StatusUnprocessableEntity))
	}

	if voted, err := service.hasBallot(session, poll.URL, user.ActivityPubURL()); err != nil {
		return derp.Wrap(err, location, "Checking ballot", poll.URL)
	} else if voted {
		return errAlreadyVoted(location)
	}

	vote := model.NewPollVote()
	vote.PollID = poll.URL
	vote.VoterURL = user.ActivityPubURL()
	vote.UserID = user.UserID
	vote.Choices = choices
	vote.CreateDate = time.Now().Unix()

	inserted, err := service.insertBallot(session, &vote)

	if err != nil {
		return derp.Wrap(err, location, "Saving ballot", poll.URL)
	}

	if !inserted {
		return errAlreadyVoted(location)
	}

	// A poll in one of this server's own direct messages: the author's inbox will find this ballot
	// already counted and change nothing, so its Update to the other participants is queued here
	if _, _, local, err := service.loadDirectPoll(session, poll.URL); err != nil {
		return derp.Wrap(err, location, "Checking for a local direct poll", poll.URL)
	} else if local {
		service.scheduleObjectUpdate(session, poll.URL)
	}

	for _, choice := range choices {

		activity := NewPollVoteActivity(user.ActivityPubURL(), authorURL, poll.URL, poll.Options[choice], vote.PollVoteID, choice)

		if _, err := service.outbox2Service.PutUserActivity(session, user.UserID, activity); err != nil {
			return derp.Wrap(err, location, "Sending vote", poll.URL)
		}
	}

	// The voter hears when the poll closes
	if !poll.EndTime.IsZero() {
		postcommit.Publish(session, service.queue, TaskPollClose, mapof.Any{
			"hostname": service.hostname,
			"pollUrl":  poll.URL,
		},
			queue.WithStartTime(poll.EndTime),
			queue.WithSignature(TaskPollClose+":"+poll.URL),
		)
	}

	return nil
}

// NewPollVoteActivity builds the Create of one vote, as Mastodon sends it: a Note whose `name` is the
// chosen option and whose `inReplyTo` is the Question, with no content, addressed to the author and
// nobody else.  Its ID is on the voter's own server, which Mastodon requires.
func NewPollVoteActivity(voterURL string, authorURL string, questionURL string, optionName string, ballotID primitive.ObjectID, choice int) streams.Document {

	note := mapof.Any{
		vocab.PropertyID:           voterURL + "/pub/votes/" + ballotID.Hex() + "/" + strconv.Itoa(choice),
		vocab.PropertyType:         vocab.ObjectTypeNote,
		vocab.PropertyName:         optionName,
		vocab.PropertyAttributedTo: voterURL,
		vocab.PropertyInReplyTo:    questionURL,
		vocab.PropertyTo:           []any{authorURL},
	}

	return streams.NewDocument(mapof.Any{
		vocab.AtContext:      vocab.ContextTypeActivityStreams,
		vocab.PropertyType:   vocab.ActivityTypeCreate,
		vocab.PropertyActor:  voterURL,
		vocab.PropertyTo:     []any{authorURL},
		vocab.PropertyObject: note,
	})
}

/******************************************
 * Changes to a poll
 ******************************************/

// Reset deletes every ballot on a local Stream's poll.  An edit that changes a poll's choices calls
// it, as Mastodon resets votes then, because the old votes no longer mean anything.
func (service *Poll) Reset(session data.Session, streamID primitive.ObjectID) error {

	if err := queries.PollVoteDeleteByPoll(session.Context(), service.collection(session), streamID.Hex()); err != nil {
		return derp.Wrap(err, "service.Poll.Reset", "Deleting ballots", streamID)
	}

	return nil
}

// scheduleUpdate queues one Update of the poll's Question.  The signature drops every duplicate
// while one is waiting, so a burst of votes federates once.
func (service *Poll) scheduleUpdate(session data.Session, streamID primitive.ObjectID) {

	postcommit.Publish(session, service.queue, TaskPollUpdate, mapof.Any{
		"hostname": service.hostname,
		"streamId": streamID.Hex(),
	},
		queue.WithDelaySeconds(pollUpdateDelay),
		queue.WithSignature(TaskPollUpdate+":"+streamID.Hex()),
	)
}

// ScheduleClose queues the task that closes a local poll when it ends.  The signature names the end
// date, so saving the Stream again queues nothing new, and a poll whose end changed gets a task of
// its own (the old one finds the dates disagree and does nothing).
func (service *Poll) ScheduleClose(session data.Session, stream *model.Stream) {

	if stream.Poll.IsEmpty() || (stream.Poll.ClosedDate > 0) || (stream.Poll.EndDate <= 0) {
		return
	}

	endDate := strconv.FormatInt(stream.Poll.EndDate, 10)

	postcommit.Publish(session, service.queue, TaskPollClose, mapof.Any{
		"hostname": service.hostname,
		"streamId": stream.StreamID.Hex(),
		"endDate":  endDate,
	},
		queue.WithStartTime(stream.Poll.EndTime()),
		queue.WithSignature(TaskPollClose+":"+stream.StreamID.Hex()+":"+endDate),
	)
}

/******************************************
 * Background tasks
 ******************************************/

// PublishUpdate federates an Update of a local poll's Question, carrying its counts as they are now
func (service *Poll) PublishUpdate(session data.Session, streamID primitive.ObjectID) error {

	const location = "service.Poll.PublishUpdate"

	stream := model.NewStream()

	if err := service.streamService.LoadByID(session, streamID, &stream); err != nil {

		if derp.IsNotFound(err) {
			return nil
		}

		return derp.Wrap(err, location, "Loading poll", streamID)
	}

	if stream.Poll.IsEmpty() || !stream.IsPublished() {
		return nil
	}

	author := model.NewUser()

	if err := service.userService.LoadByID(session, stream.AttributedTo.UserID, &author); err != nil {

		if derp.IsNotFound(err) {
			return nil
		}

		return derp.Wrap(err, location, "Loading poll author", stream.AttributedTo.UserID)
	}

	if err := service.sendStreamUpdate(session, &author, &stream); err != nil {
		return derp.Wrap(err, location, "Sending poll Update", streamID)
	}

	return nil
}

// sendStreamUpdate sends an Update of a Stream's Question with its counts as they are now.
//
// RULE: A poll's Update is transient.  It is never Outbox.Publish (publish_outbox), which writes an
// OutboxMessage, emails every email Follower, and has a parent Stream Announce it: a busy poll would
// email every subscriber once a minute.  It goes through Outbox2.Send instead, ActivityPub only, with
// no record, to the post's own audience (its to and cc, and the author's followers when it is
// public) and to every remote actor who voted on it, as Mastodon sends a poll's Updates to its voters.
func (service *Poll) sendStreamUpdate(session data.Session, author *model.User, stream *model.Stream) error {

	const location = "service.Poll.sendStreamUpdate"

	voters, err := service.remoteVoters(session, stream.StreamID.Hex())

	if err != nil {
		return derp.Wrap(err, location, "Listing remote voters", stream.StreamID)
	}

	object := service.streamJSONLD(session, stream)

	// Our own copy, so local readers see the new counts at once
	if err := service.cacheDocument(streams.NewDocument(object)); err != nil {
		derp.Report(derp.Wrap(err, location, "Caching poll", stream.StreamID))
	}

	activity := PollUpdateActivity(object, author.ActivityPubURL(), author.ActivityPubFollowersURL(), voters, stream.PollUpdateID())

	if err := service.sendTransient(session, activity); err != nil {
		return derp.Wrap(err, location, "Sending Update", stream.StreamID)
	}

	return nil
}

// PollUpdateActivity builds the transient Update of a Stream's Question: addressed as the post is
// (its to and cc), plus the author's followers when the post is public, plus every remote voter.
// A post that is not public never gains Public or the followers collection here, so a Circle-only
// poll's Update reaches only the people it named and the people who voted.
func PollUpdateActivity(object mapof.Any, actorURL string, followersURL string, voters []string, activityID string) mapof.Any {

	document := streams.NewDocument(object)

	to := make([]string, 0)
	cc := make([]string, 0)

	for value := range document.Get(vocab.PropertyTo).Range() {
		if id := value.ID(); id != "" {
			to = append(to, id)
		}
	}

	for value := range document.Get(vocab.PropertyCC).Range() {
		if id := value.ID(); id != "" {
			cc = append(cc, id)
		}
	}

	if document.IsPublic() && (followersURL != "") && !slices.Contains(cc, followersURL) {
		cc = append(cc, followersURL)
	}

	for _, voter := range voters {
		if (voter != "") && (voter != actorURL) && !slices.Contains(to, voter) && !slices.Contains(cc, voter) {
			cc = append(cc, voter)
		}
	}

	activity := mapof.Any{
		vocab.AtContext:      vocab.ContextTypeActivityStreams,
		vocab.PropertyID:     activityID,
		vocab.PropertyType:   vocab.ActivityTypeUpdate,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyObject: object,
	}

	if len(to) > 0 {
		activity[vocab.PropertyTo] = to
	}

	if len(cc) > 0 {
		activity[vocab.PropertyCC] = cc
	}

	return activity
}

// CloseLocal closes a local poll that has ended: it marks the poll closed, federates the final
// Update (which carries `closed`), and tells the author and every local voter.  It returns the number
// of seconds to wait when it ran early, and does nothing when the poll's end date is no longer
// `endDate` (it was edited, and a newer task owns it).
func (service *Poll) CloseLocal(session data.Session, streamID primitive.ObjectID, endDate int64) (int, error) {

	const location = "service.Poll.CloseLocal"

	stream := model.NewStream()

	if err := service.streamService.LoadByID(session, streamID, &stream); err != nil {

		if derp.IsNotFound(err) {
			return 0, nil
		}

		return 0, derp.Wrap(err, location, "Loading poll", streamID)
	}

	if stream.Poll.IsEmpty() || (stream.Poll.EndDate != endDate) {
		return 0, nil
	}

	now := time.Now()

	if wait := stream.Poll.EndDate - now.Unix(); wait > 0 {
		return int(wait), nil
	}

	// RULE: Only the caller that flips closedDate notifies anyone, so a task that runs twice, or on
	// two servers at once, notifies once
	claimed, err := queries.PollClaimClose(session.Context(), service.streamService.collection(session), streamID, now.Unix())

	if err != nil {
		return 0, derp.Wrap(err, location, "Claiming poll close", streamID)
	}

	if !claimed {
		return 0, nil
	}

	stream.Poll.ClosedDate = now.Unix()

	author := model.NewUser()

	if err := service.userService.LoadByID(session, stream.AttributedTo.UserID, &author); err != nil {

		if derp.IsNotFound(err) {
			return 0, nil
		}

		return 0, derp.Wrap(err, location, "Loading poll author", stream.AttributedTo.UserID)
	}

	// The final Update, so every server shows the poll closed with its final counts (transient, as
	// every poll Update is: see sendStreamUpdate)
	if stream.IsPublished() {
		if err := service.sendStreamUpdate(session, &author, &stream); err != nil {
			return 0, derp.Wrap(err, location, "Sending final Update", streamID)
		}
	}

	summary := plainText(stream.Content.HTML)

	// The author hears that their poll ended
	if err := service.notificationService.NotifyPollClosed(session, &author, stream.AttributedTo, stream.ActivityPubURL(), stream.StreamID, summary); err != nil {
		derp.Report(derp.Wrap(err, location, "Notifying poll author", streamID))
	}

	// So does every local User who voted on it
	if err := service.notifyLocalVoters(session, stream.StreamID.Hex(), stream.AttributedTo, stream.ActivityPubURL(), stream.StreamID, summary); err != nil {
		return 0, derp.Wrap(err, location, "Notifying local voters", streamID)
	}

	return 0, nil
}

// CloseRemote tells the local Users who voted on another server's poll that it has ended.  It reads
// the Question from its author's server, never the cache, because a cached copy can be a week old and
// the author may have extended the poll; one that has not ended yet returns the seconds to wait.
func (service *Poll) CloseRemote(session data.Session, pollURL string) (int, error) {

	const location = "service.Poll.CloseRemote"

	question, err := service.activityService.AppClient().Load(pollURL, ascache.WithWriteOnly(), ascache.WithMinAge(time.Minute))

	if err != nil {
		// The poll's server is gone or refusing us; the voters are told nothing rather than retried forever
		log.Debug().Str("location", location).Str("pollUrl", pollURL).Err(err).Msg("Cannot load the closed poll")
		return 0, nil
	}

	remote, ok := model.ParseRemotePoll(question)

	if !ok {
		return 0, nil
	}

	now := time.Now()

	if !remote.IsExpired(now) {

		// An extended poll waits for its new end; one with no end waits for the author's Update
		if remote.EndTime.IsZero() {
			return 0, nil
		}

		return max(60, int(remote.EndTime.Sub(now).Seconds())), nil
	}

	author := model.PersonLink{ProfileURL: question.AttributedTo().ID()}

	if actor, err := question.AttributedTo().Load(); err == nil {
		author = actorPersonLink(actor)
	}

	return 0, service.notifyLocalVoters(session, pollURL, author, pollURL, primitive.NilObjectID, plainText(question.Content()))
}

// notifyLocalVoters sends a POLL notification to every local User with a ballot on the poll
func (service *Poll) notifyLocalVoters(session data.Session, pollID string, author model.PersonLink, objectURL string, streamID primitive.ObjectID, summary string) error {

	const location = "service.Poll.notifyLocalVoters"

	voterIDs, err := queries.PollVoteLocalVoters(session.Context(), service.collection(session), pollID)

	if err != nil {
		return derp.Wrap(err, location, "Listing local voters", pollID)
	}

	for _, voterID := range voterIDs {

		voter := model.NewUser()

		if err := service.userService.LoadByID(session, voterID, &voter); err != nil {
			continue // A voter who has since left has no one to tell
		}

		if err := service.notificationService.NotifyPollClosed(session, &voter, author, objectURL, streamID, summary); err != nil {
			derp.Report(derp.Wrap(err, location, "Notifying voter", voterID))
		}
	}

	return nil
}

// ForgetRemoteQuestion drops the cached copy of a remote poll when its author sends an Update, so
// the next read fetches the counts as they are now.  Only a Question on the sending actor's own
// server is dropped, so no server can evict another's documents (BUG-223's rule, applied to a
// delete).  The cache is never written from the activity itself: the author's server is the one
// source of a poll's counts, and a fetch reaches it through the normal client stack.
func (service *Poll) ForgetRemoteQuestion(activity streams.Document, document streams.Document) {

	if activity.Type() != vocab.ActivityTypeUpdate {
		return
	}

	if document.Type() != vocab.ActivityTypeQuestion {
		return
	}

	if !sameOrigin(document.ID(), activity.ActorID()) {
		return
	}

	if err := service.activityService.Delete(document.ID()); err != nil {
		derp.Report(derp.Wrap(err, "service.Poll.ForgetRemoteQuestion", "Removing cached poll", document.ID()))
	}
}

// CanSeeQuestion returns TRUE if a local User (zero for a visitor who is not signed in) may see or
// vote on a Question: anyone for a public poll; its author and the actors it names for a poll in a
// direct message; and, for a followers-only poll, anyone who follows its author.  A followers-only
// Question names its author's followers collection, never each follower, so a literal match alone
// would refuse every follower.
func (service *Poll) CanSeeQuestion(session data.Session, userID primitive.ObjectID, question streams.Document) bool {

	actorURL := ""

	if !userID.IsZero() {
		actorURL = service.locatorService.UserURL(userID)
	}

	if model.QuestionRecipientsInclude(question, actorURL) {
		return true
	}

	if actorURL == "" {
		return false
	}

	authorURL := question.AttributedTo().ID()

	if authorURL == "" {
		return false
	}

	// The User must follow the author...
	following := model.NewFollowing()

	if err := service.followingService.LoadByURL(session, userID, authorURL, &following); err != nil {
		return false
	}

	// ...and the Question must be addressed to the author's followers collection
	author, err := service.activityService.UserClient(userID).Load(authorURL, ascache.WithStaleAllowed())

	if err != nil {
		return false
	}

	return model.QuestionAddressedTo(question, author.Followers().ID())
}
