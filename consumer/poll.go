package consumer

import (
	"strconv"
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// PollUpdate federates an Update of a local poll's Question with its counts as they are now.  Votes
// queue it with a signature and a delay, so a burst of votes sends one Update.
func PollUpdate(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.PollUpdate"

	streamID, err := primitive.ObjectIDFromHex(args.GetString("streamId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid streamId", args.GetString("streamId")))
	}

	if err := factory.Poll().PublishUpdate(session, streamID); err != nil {
		return queue.Error(derp.Wrap(err, location, "Publishing poll Update", streamID))
	}

	return queue.Success()
}

// PollClose runs when a poll ends.  For a local poll (streamId) it marks the poll closed, federates
// the final Update, and notifies the author and local voters, once however often it runs.  For a
// remote poll (pollUrl) it notifies the local Users who voted on it.
func PollClose(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.PollClose"

	if pollURL := args.GetString("pollUrl"); pollURL != "" {

		if err := factory.Poll().CloseRemote(session, pollURL); err != nil {
			return queue.Error(derp.Wrap(err, location, "Closing remote poll", pollURL))
		}

		return queue.Success()
	}

	streamID, err := primitive.ObjectIDFromHex(args.GetString("streamId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid streamId", args.GetString("streamId")))
	}

	endDate, err := strconv.ParseInt(args.GetString("endDate"), 10, 64)

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid endDate", args.GetString("endDate")))
	}

	wait, err := factory.Poll().CloseLocal(session, streamID, endDate)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Closing poll", streamID))
	}

	// A task that started early (clock skew between servers) waits for the poll to end
	if wait > 0 {
		return queue.Requeue(time.Duration(wait) * time.Second)
	}

	return queue.Success()
}
