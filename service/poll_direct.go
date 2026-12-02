package service

import (
	"strconv"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A poll in a direct or group message is a Question stored as one of its author's Objects, like any
// direct message, and addressed only to the conversation's participants.  Its ballots are kept under
// the Object's URL.  Only the participants may vote (ReceiveVote checks the Object's Permissions),
// and every Update of it is sent transiently (Outbox2.Send, no outbox record) to the same `to` and
// `cc` as the message itself, never to Public or to followers.  This is how Mastodon federates a poll
// on a direct-visibility status.

// DirectQuestion turns a direct message's Note into the Question that carries its poll, with no
// votes yet.  The message keeps its addressing, content, and tags.
func DirectQuestion(note mapof.Any, poll model.StreamPoll, now time.Time) mapof.Any {

	for key, value := range model.PollJSONLD(poll, model.NewPollTally(len(poll.Options)), now) {
		note[key] = value
	}

	if poll.HideTotals {
		note[model.PropertyPollHideTotals] = true
	}

	return note
}

// loadDirectPoll loads the poll in one of this server's direct messages, and reports FALSE when the
// URL names no such Object, or one that is not a poll
func (service *Poll) loadDirectPoll(session data.Session, objectURL string) (model.Object, model.StreamPoll, bool, error) {

	const location = "service.Poll.loadDirectPoll"

	object := model.NewObject()
	userID, objectID, err := service.locatorService.ParseObject(objectURL)

	if err != nil {
		return object, model.StreamPoll{}, false, nil
	}

	if err := service.objectService.LoadByID(session, userID, objectID, &object); err != nil {

		if derp.IsNotFound(err) {
			return object, model.StreamPoll{}, false, nil
		}

		return object, model.StreamPoll{}, false, derp.Wrap(err, location, "Loading direct message", objectURL)
	}

	remote, ok := model.ParseRemotePoll(streams.NewDocument(object.Value))

	if !ok {
		return object, model.StreamPoll{}, false, nil
	}

	return object, remote.StreamPoll(object.Value.GetBool(model.PropertyPollHideTotals), time.Now()), true, nil
}

// scheduleObjectUpdate queues one Update of a direct message's poll, signed so a burst of votes sends one
func (service *Poll) scheduleObjectUpdate(session data.Session, objectURL string) {

	postcommit.Publish(session, service.queue, TaskPollUpdate, mapof.Any{
		"hostname":  service.hostname,
		"objectUrl": objectURL,
	},
		queue.WithDelaySeconds(pollUpdateDelay),
		queue.WithSignature(TaskPollUpdate+":"+objectURL),
	)
}

// ScheduleCloseDirect queues the task that closes a direct message's poll when it ends
func (service *Poll) ScheduleCloseDirect(session data.Session, objectURL string, poll model.StreamPoll) {

	if poll.IsEmpty() || (poll.EndDate <= 0) {
		return
	}

	endDate := strconv.FormatInt(poll.EndDate, 10)

	postcommit.Publish(session, service.queue, TaskPollClose, mapof.Any{
		"hostname":  service.hostname,
		"objectUrl": objectURL,
		"endDate":   endDate,
	},
		queue.WithStartTime(poll.EndTime()),
		queue.WithSignature(TaskPollClose+":"+objectURL+":"+endDate),
	)
}

// PublishDirectUpdate writes a direct message's poll counts into its Object and sends an Update of it
// to the conversation's participants, and to no one else
func (service *Poll) PublishDirectUpdate(session data.Session, objectURL string) error {

	const location = "service.Poll.PublishDirectUpdate"

	object, poll, found, err := service.loadDirectPoll(session, objectURL)

	if err != nil {
		return derp.Wrap(err, location, "Loading poll", objectURL)
	}

	if !found {
		return nil
	}

	tally, err := queries.PollVoteTally(session.Context(), service.collection(session), objectURL, len(poll.Options))

	if err != nil {
		return derp.Wrap(err, location, "Counting votes", objectURL)
	}

	object.Value = DirectQuestionWithTally(object.Value, poll, tally, time.Now())

	if err := service.objectService.Save(session, &object, "Poll counts"); err != nil {
		return derp.Wrap(err, location, "Saving poll counts", objectURL)
	}

	// Transient, as every poll Update is: no outbox record, ActivityPub only, to the participants
	activity := DirectQuestionUpdate(object.Value)
	activity.SetProperty(vocab.PropertyID, objectURL+"#poll-updates/"+primitive.NewObjectID().Hex())

	if err := service.sendTransient(session, activity.Map()); err != nil {
		return derp.Wrap(err, location, "Sending Update to participants", objectURL)
	}

	return nil
}

// DirectQuestionWithTally replaces a stored Question's counts (and `closed`) with the tally's, as
// PollJSONLD publishes them, leaving its addressing, content, and tags as they are
func DirectQuestionWithTally(value mapof.Any, poll model.StreamPoll, tally model.PollTally, now time.Time) mapof.Any {

	delete(value, vocab.PropertyOneOf)
	delete(value, vocab.PropertyAnyOf)
	delete(value, vocab.PropertyClosed)

	for key, item := range model.PollJSONLD(poll, tally, now) {
		value[key] = item
	}

	return value
}

// DirectQuestionUpdate builds the Update of a direct message's Question, addressed exactly as the
// message is: its own `to` and `cc`, and never Public
func DirectQuestionUpdate(value mapof.Any) streams.Document {

	activity := mapof.Any{
		vocab.AtContext:      vocab.ContextTypeActivityStreams,
		vocab.PropertyType:   vocab.ActivityTypeUpdate,
		vocab.PropertyActor:  value.GetString(vocab.PropertyAttributedTo),
		vocab.PropertyObject: value,
	}

	for _, property := range []string{vocab.PropertyTo, vocab.PropertyCC} {
		if recipients, ok := value[property]; ok {
			activity[property] = recipients
		}
	}

	return streams.NewDocument(activity)
}

// CloseDirect closes a direct message's poll that has ended: it marks it closed, sends the final
// Update to the participants, and tells its author and local voters.  It returns the seconds to wait
// when it ran early, and does nothing when the end date is no longer `endDate`.
func (service *Poll) CloseDirect(session data.Session, objectURL string, endDate int64) (int, error) {

	const location = "service.Poll.CloseDirect"

	object, poll, found, err := service.loadDirectPoll(session, objectURL)

	if err != nil {
		return 0, derp.Wrap(err, location, "Loading poll", objectURL)
	}

	if !found || (poll.EndDate != endDate) {
		return 0, nil
	}

	now := time.Now()

	if wait := poll.EndDate - now.Unix(); wait > 0 {
		return int(wait), nil
	}

	// RULE: Only the caller that writes `closed` notifies anyone
	claimed, err := queries.PollClaimCloseObject(session.Context(), service.objectService.collection(session), object.ObjectID, time.Unix(poll.EndDate, 0).UTC().Format(time.RFC3339))

	if err != nil {
		return 0, derp.Wrap(err, location, "Claiming poll close", objectURL)
	}

	if !claimed {
		return 0, nil
	}

	if err := service.PublishDirectUpdate(session, objectURL); err != nil {
		return 0, derp.Wrap(err, location, "Sending final Update", objectURL)
	}

	author := model.NewUser()

	if err := service.userService.LoadByID(session, object.UserID, &author); err != nil {

		if derp.IsNotFound(err) {
			return 0, nil
		}

		return 0, derp.Wrap(err, location, "Loading poll author", object.UserID)
	}

	summary := plainText(streams.NewDocument(object.Value).Content())

	if err := service.notificationService.NotifyPollClosed(session, &author, author.PersonLink(), objectURL, primitive.NilObjectID, summary); err != nil {
		derp.Report(derp.Wrap(err, location, "Notifying poll author", objectURL))
	}

	if err := service.notifyLocalVoters(session, objectURL, author.PersonLink(), objectURL, primitive.NilObjectID, summary); err != nil {
		return 0, derp.Wrap(err, location, "Notifying local voters", objectURL)
	}

	return 0, nil
}
