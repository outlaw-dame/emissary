package queries

import (
	"context"
	"errors"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

/******************************************
 * Conversation Log
 *
 * Each User has one ConversationLog document, built exactly like an AccessLog
 * (accessLog.go): a counter and the newest entries, each appended by ONE atomic
 * update, so any number of servers can append at once and a reader never sees a
 * gap.  It is the durable stream behind /@me/streams/conversations, which tells
 * an open conversation view that the User's direct messages changed.  Entries
 * carry no content: never a thread, a sender, or text.
 ******************************************/

// ConversationLogCollection is the collection that holds every User's conversation log
const ConversationLogCollection = "ConversationLog"

// ConversationLogRetain is how many entries each conversation log keeps. A reader only needs to know that
// something changed since it last looked, so a short log is enough: a reader further behind is told the
// older entries are gone, and refreshes in full, which is what any entry would have asked of it.
const ConversationLogRetain = 20

// AppendConversationLog adds one entry to the User's conversation log and returns the sequence it was given.
func AppendConversationLog(ctx context.Context, session data.Session, userID primitive.ObjectID, createDate int64) (int64, error) {

	const location = "queries.AppendConversationLog"

	sequence, err := appendLog(ctx, session, ConversationLogCollection, userID, ConversationLogRetain, bson.M{
		"createDate": bson.M{"$literal": createDate},
	})

	if err != nil {
		return 0, derp.Wrap(err, location, "Appending to conversation log", userID)
	}

	return sequence, nil
}

// LoadConversationLogAfter returns one page of the User's conversation log for a reader at `after`: the
// counter, the oldest retained sequence, and at most `limit` entries numbered above `after`, oldest first.
// A User whose conversations never changed gets an empty page, not an error.
func LoadConversationLogAfter(ctx context.Context, session data.Session, userID primitive.ObjectID, after int64, limit int) (model.ConversationLogPage, error) {

	const location = "queries.LoadConversationLogAfter"

	collection := mongoCollection(session.Collection(ConversationLogCollection))

	if collection == nil {
		return model.ConversationLogPage{}, derp.Internal(location, "Collection must be a MongoDB collection")
	}

	result := model.ConversationLogPage{}

	if err := collection.FindOne(ctx, bson.M{"_id": userID}, logPageProjection(after, limit)).Decode(&result); err != nil {

		if errors.Is(err, mongo.ErrNoDocuments) {
			return model.ConversationLogPage{}, nil
		}

		return model.ConversationLogPage{}, derp.Wrap(err, location, "Loading conversation log page", userID)
	}

	return result, nil
}

// DeleteConversationLog removes the User's conversation log. Its next change starts a new log from 1, and
// every browser still holding an offset into the old one is told it is gone.
func DeleteConversationLog(ctx context.Context, session data.Session, userID primitive.ObjectID) error {

	const location = "queries.DeleteConversationLog"

	collection := mongoCollection(session.Collection(ConversationLogCollection))

	if collection == nil {
		return derp.Internal(location, "Collection must be a MongoDB collection")
	}

	if _, err := collection.DeleteOne(ctx, bson.M{"_id": userID}); err != nil {
		return derp.Wrap(err, location, "Deleting conversation log", userID)
	}

	return nil
}
