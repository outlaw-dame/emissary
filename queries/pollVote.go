package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// The PollVote collection holds one ballot per (poll, voter).  Every write here is one atomic
// statement against the unique idx_PollVote_Poll_Voter index, so two servers handling votes from the
// same voter at once can never count that voter twice.  See model.PollVote.

// PollVoteInsert casts a whole ballot at once, and returns FALSE (with no error) when this voter
// already has one.  It is how a local User votes (the Mastodon API and the web form send every
// choice in one request) and how a remote vote on a single-choice poll is recorded.
func PollVoteInsert(ctx context.Context, collection data.Collection, vote *model.PollVote) (bool, error) {

	const location = "queries.PollVoteInsert"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	if _, err := m.InsertOne(ctx, vote); err != nil {

		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}

		return false, derp.Wrap(err, location, "Inserting ballot", vote.PollID, vote.VoterURL)
	}

	return true, nil
}

// PollVoteAddChoice adds one choice to a voter's ballot on a multiple-choice poll, creating the
// ballot if it is the voter's first.  Mastodon sends one Note per choice, so a remote voter's ballot
// on an anyOf poll arrives a choice at a time.  It returns FALSE when the ballot already held the
// choice (a redelivery), so nothing changed.
//
// It tries a plain update first, so a ballot that already exists never meets the unique index: inside
// a transaction (every inbox POST runs in one) a duplicate-key error aborts the whole transaction.
// Only a first choice upserts.  Two upserts for the same new ballot can race: outside a transaction
// the loser retries once as a plain update; inside one, its transaction is aborted and the sender's
// retry finds the ballot and takes the update path.
func PollVoteAddChoice(ctx context.Context, collection data.Collection, vote *model.PollVote, choice int) (bool, error) {

	const location = "queries.PollVoteAddChoice"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	// A ballot that exists takes the choice with a plain update
	existing, err := m.UpdateOne(ctx, bson.M{"pollId": vote.PollID, "voterUrl": vote.VoterURL}, bson.M{"$addToSet": bson.M{"choices": choice}})

	if err != nil {
		return false, derp.Wrap(err, location, "Adding choice to ballot", vote.PollID, vote.VoterURL)
	}

	if existing.MatchedCount > 0 {
		return existing.ModifiedCount > 0, nil
	}

	filter := bson.M{
		"pollId":   vote.PollID,
		"voterUrl": vote.VoterURL,
		"choices":  bson.M{"$ne": choice},
	}

	// RULE: Zero IDs are left out, as the model's omitempty leaves them out of an insert, so the
	// partial userId index holds local voters only
	onInsert := bson.M{
		"_id":        vote.PollVoteID,
		"createDate": vote.CreateDate,
	}

	if !vote.StreamID.IsZero() {
		onInsert["streamId"] = vote.StreamID
	}

	if !vote.UserID.IsZero() {
		onInsert["userId"] = vote.UserID
	}

	update := bson.M{
		"$addToSet":    bson.M{"choices": choice},
		"$setOnInsert": onInsert,
	}

	result, err := m.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if err == nil {
		return (result.ModifiedCount + result.UpsertedCount) > 0, nil
	}

	// A duplicate key means the ballot exists: either another server created it a moment ago, or
	// it already holds this choice (so the filter's $ne missed it and the upsert tried to insert)
	if !mongo.IsDuplicateKeyError(err) {
		return false, derp.Wrap(err, location, "Adding choice to ballot", vote.PollID, vote.VoterURL)
	}

	result, err = m.UpdateOne(ctx, filter, bson.M{"$addToSet": bson.M{"choices": choice}})

	if err != nil {
		return false, derp.Wrap(err, location, "Adding choice to existing ballot", vote.PollID, vote.VoterURL)
	}

	return result.ModifiedCount > 0, nil
}

// PollVoteTally counts a poll's ballots: the number of voters, and the votes for each option.  It is
// read from the ballots every time, never from a stored counter, so it is always exact.
func PollVoteTally(ctx context.Context, collection data.Collection, pollID string, options int) (model.PollTally, error) {

	const location = "queries.PollVoteTally"

	result := model.NewPollTally(options)
	m := mongoCollection(collection)

	if m == nil {
		return result, derp.Internal(location, "Invalid collection")
	}

	voters, err := m.CountDocuments(ctx, bson.M{"pollId": pollID})

	if err != nil {
		return result, derp.Wrap(err, location, "Counting voters", pollID)
	}

	result.Voters = int(voters)

	if voters == 0 {
		return result, nil
	}

	counts := make([]struct {
		Choice int `bson:"_id"`
		Count  int `bson:"count"`
	}, 0, options)

	if err := pipeline(ctx, collection, &counts, bson.A{
		bson.M{"$match": bson.M{"pollId": pollID}},
		bson.M{"$unwind": "$choices"},
		bson.M{"$group": bson.M{"_id": "$choices", "count": bson.M{"$sum": 1}}},
	}); err != nil {
		return result, derp.Wrap(err, location, "Counting votes", pollID)
	}

	for _, count := range counts {
		if (count.Choice >= 0) && (count.Choice < options) {
			result.Counts[count.Choice] = count.Count
		}
	}

	return result, nil
}

// PollVoteLoad loads one voter's ballot on one poll
func PollVoteLoad(ctx context.Context, collection data.Collection, pollID string, voterURL string, result *model.PollVote) error {

	const location = "queries.PollVoteLoad"

	m := mongoCollection(collection)

	if m == nil {
		return derp.Internal(location, "Invalid collection")
	}

	if err := m.FindOne(ctx, bson.M{"pollId": pollID, "voterUrl": voterURL}).Decode(result); err != nil {

		if err == mongo.ErrNoDocuments {
			return derp.NotFound(location, "Ballot not found", pollID)
		}

		return derp.Wrap(err, location, "Loading ballot", pollID)
	}

	return nil
}

// PollVoteQueryByUser returns one local User's ballots on any of the listed polls, keyed by pollId,
// with one query for a whole timeline.
func PollVoteQueryByUser(ctx context.Context, collection data.Collection, userID primitive.ObjectID, pollIDs []string) (map[string]model.PollVote, error) {

	const location = "queries.PollVoteQueryByUser"

	result := make(map[string]model.PollVote, len(pollIDs))

	if userID.IsZero() || (len(pollIDs) == 0) {
		return result, nil
	}

	m := mongoCollection(collection)

	if m == nil {
		return result, derp.Internal(location, "Invalid collection")
	}

	cursor, err := m.Find(ctx, bson.M{"userId": userID, "pollId": bson.M{"$in": pollIDs}})

	if err != nil {
		return result, derp.Wrap(err, location, "Querying ballots", userID)
	}

	votes := make([]model.PollVote, 0, len(pollIDs))

	if err := cursor.All(ctx, &votes); err != nil {
		return result, derp.Wrap(err, location, "Reading ballots", userID)
	}

	for _, vote := range votes {
		result[vote.PollID] = vote
	}

	return result, nil
}

// PollVoteLocalVoters returns the local Users who voted on a poll, so they can hear when it closes
func PollVoteLocalVoters(ctx context.Context, collection data.Collection, pollID string) ([]primitive.ObjectID, error) {

	const location = "queries.PollVoteLocalVoters"

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Invalid collection")
	}

	values, err := m.Distinct(ctx, "userId", bson.M{"pollId": pollID, "userId": bson.M{"$exists": true, "$ne": primitive.NilObjectID}})

	if err != nil {
		return nil, derp.Wrap(err, location, "Listing local voters", pollID)
	}

	result := make([]primitive.ObjectID, 0, len(values))

	for _, value := range values {
		if userID, ok := value.(primitive.ObjectID); ok && !userID.IsZero() {
			result = append(result, userID)
		}
	}

	return result, nil
}

// PollVoteDeleteByPoll removes every ballot on a poll: when its Stream is deleted, or when an edit
// changes its choices (as Mastodon does, because the old votes no longer mean anything).
func PollVoteDeleteByPoll(ctx context.Context, collection data.Collection, pollID string) error {

	const location = "queries.PollVoteDeleteByPoll"

	m := mongoCollection(collection)

	if m == nil {
		return derp.Internal(location, "Invalid collection")
	}

	if _, err := m.DeleteMany(ctx, bson.M{"pollId": pollID}); err != nil {
		return derp.Wrap(err, location, "Deleting ballots", pollID)
	}

	return nil
}

// PollClaimClose marks a Stream's poll closed, and returns TRUE only for the one caller whose update
// found it still open.  The close task runs this before it notifies anyone, so a task that runs
// twice, or on two servers at once, notifies the voters once.
func PollClaimClose(ctx context.Context, collection data.Collection, streamID primitive.ObjectID, now int64) (bool, error) {

	const location = "queries.PollClaimClose"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"_id":             streamID,
		"poll.options.0":  bson.M{"$exists": true},
		"poll.closedDate": bson.M{"$in": bson.A{nil, 0}},
	}

	result, err := m.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"poll.closedDate": now}})

	if err != nil {
		return false, derp.Wrap(err, location, "Claiming poll close", streamID)
	}

	return result.ModifiedCount == 1, nil
}

// PollClaimCloseObject marks a direct message's poll closed by writing its Question's `closed`, and
// returns TRUE only for the one caller whose update found it still open
func PollClaimCloseObject(ctx context.Context, collection data.Collection, objectID primitive.ObjectID, closed string) (bool, error) {

	const location = "queries.PollClaimCloseObject"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"_id":          objectID,
		"value.type":   "Question",
		"value.closed": bson.M{"$exists": false},
	}

	result, err := m.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"value.closed": closed}})

	if err != nil {
		return false, derp.Wrap(err, location, "Claiming poll close", objectID)
	}

	return result.ModifiedCount == 1, nil
}

// PollVoteRemoteVoters returns the remote actors who voted on a poll, so its Updates reach them
func PollVoteRemoteVoters(ctx context.Context, collection data.Collection, pollID string) ([]string, error) {

	const location = "queries.PollVoteRemoteVoters"

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Invalid collection")
	}

	values, err := m.Distinct(ctx, "voterUrl", bson.M{"pollId": pollID, "userId": bson.M{"$exists": false}})

	if err != nil {
		return nil, derp.Wrap(err, location, "Listing remote voters", pollID)
	}

	result := make([]string, 0, len(values))

	for _, value := range values {
		if voterURL, ok := value.(string); ok && voterURL != "" {
			result = append(result, voterURL)
		}
	}

	return result, nil
}
