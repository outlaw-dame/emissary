package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// fakeReactionDeps records what processInboxReaction asked of the services
type fakeReactionDeps struct {
	loadErr      error
	followingErr error
	responses    []string
	newsItems    []string
	originTypes  []string
	quotes       []string
	signers      []string // The signed actor each quote was bound to
	localQuote   bool
}

func (deps *fakeReactionDeps) LoadDocument(_ primitive.ObjectID, url string) (streams.Document, error) {
	if deps.loadErr != nil {
		return streams.NilDocument(), deps.loadErr
	}
	return streams.NewDocument(mapof.Any{vocab.PropertyID: url, vocab.PropertyType: vocab.ObjectTypeNote}), nil
}

func (deps *fakeReactionDeps) AddResponseCollectionItem(objectID string, _ string, _ string) error {
	deps.responses = append(deps.responses, objectID)
	return nil
}

func (deps *fakeReactionDeps) LoadFollowing(_ primitive.ObjectID, followingID primitive.ObjectID, following *model.Following) error {
	if deps.followingErr != nil {
		return deps.followingErr
	}
	following.FollowingID = followingID
	return nil
}

func (deps *fakeReactionDeps) ReceiveQuoteAnnounce(_ *model.User, signedActorID string, announce streams.Document, quoted streams.Document) (bool, error) {
	deps.quotes = append(deps.quotes, announce.ID()+" quotes "+quoted.ID())
	deps.signers = append(deps.signers, signedActorID)
	return deps.localQuote, nil
}

func (deps *fakeReactionDeps) SaveNewsItem(_ *model.Following, document streams.Document, originType string) error {
	deps.newsItems = append(deps.newsItems, document.ID())
	deps.originTypes = append(deps.originTypes, originType)
	return nil
}

// TestProcessInboxReaction_Branches drives every outcome of the task against fake services
func TestProcessInboxReaction_Branches(t *testing.T) {

	user := model.NewUser()
	post := "https://remote.example/posts/1"
	followingID := primitive.NewObjectID().Hex()

	args := func(withFollowing bool) mapof.Any {
		result := mapof.Any{"objectId": post, "activityId": "https://remote.example/likes/1", "activityType": vocab.ActivityTypeAnnounce, "originType": model.OriginTypeAnnounce}
		if withFollowing {
			result["followingId"] = followingID
		}
		return result
	}

	t.Run("A followed actor's reaction is counted and reaches the newsfeed", func(t *testing.T) {
		deps := &fakeReactionDeps{}
		result := processInboxReaction(deps, &user, args(true))
		require.Equal(t, queue.Success().Status, result.Status)
		require.Equal(t, []string{post}, deps.responses)
		require.Equal(t, []string{post}, deps.newsItems)
		require.Equal(t, []string{model.OriginTypeAnnounce}, deps.originTypes)
	})

	t.Run("Without a followingId it is counted, and stays out of the newsfeed", func(t *testing.T) {
		deps := &fakeReactionDeps{}
		require.Equal(t, queue.Success().Status, processInboxReaction(deps, &user, args(false)).Status)
		require.Equal(t, []string{post}, deps.responses)
		require.Empty(t, deps.newsItems)
	})

	t.Run("A post that is gone ends the task, writing nothing", func(t *testing.T) {
		deps := &fakeReactionDeps{loadErr: derp.NotFound("test", "gone")}
		result := processInboxReaction(deps, &user, args(true))
		require.Equal(t, queue.Success().Status, result.Status)
		require.Nil(t, result.Error)
		require.Empty(t, deps.responses)
		require.Empty(t, deps.newsItems)
	})

	t.Run("A throttling host requeues", func(t *testing.T) {
		deps := &fakeReactionDeps{loadErr: derp.Internal("test", "slow down", derp.WithCode(429))}
		require.Equal(t, queue.Requeue(0).Status, processInboxReaction(deps, &user, args(true)).Status)
	})

	t.Run("A server error retries", func(t *testing.T) {
		deps := &fakeReactionDeps{loadErr: derp.Internal("test", "down")}
		require.Equal(t, queue.Error(nil).Status, processInboxReaction(deps, &user, args(true)).Status)
	})

	t.Run("A follow ended meanwhile keeps the count and skips the newsfeed", func(t *testing.T) {
		deps := &fakeReactionDeps{followingErr: derp.NotFound("test", "unfollowed")}
		require.Equal(t, queue.Success().Status, processInboxReaction(deps, &user, args(true)).Status)
		require.Equal(t, []string{post}, deps.responses)
		require.Empty(t, deps.newsItems)
	})
}

// TestProcessInboxReaction_QuoteAnnounce drives an FEP-dd4b quote (an Announce with commentary): the Announce
// itself reaches the newsfeed as a post quoting the object, a quote of a remote post is still counted as a share,
// and a quote of a local post is recorded (or refused) by its policy alone
func TestProcessInboxReaction_QuoteAnnounce(t *testing.T) {

	user := model.NewUser()
	post := "https://remote.example/posts/1"
	announce := "https://remote.example/announces/1"

	args := mapof.Any{"objectId": post, "activityId": announce, "activityType": vocab.ActivityTypeAnnounce, "originType": model.OriginTypeAnnounce, "followingId": primitive.NewObjectID().Hex(), "quote": true, "actorId": "https://remote.example/users/alice"}

	t.Run("A quote of a remote post is a share, and its own post in the newsfeed", func(t *testing.T) {
		deps := &fakeReactionDeps{}
		require.Equal(t, queue.Success().Status, processInboxReaction(deps, &user, args).Status)
		require.Equal(t, []string{announce + " quotes " + post}, deps.quotes)
		require.Equal(t, []string{post}, deps.responses)
		require.Equal(t, []string{announce}, deps.newsItems, "the Announce, with its commentary, is the newsfeed item")
		require.Equal(t, []string{model.OriginTypePrimary}, deps.originTypes)
	})

	t.Run("A quote of a local post is recorded by its policy, never as a bare share", func(t *testing.T) {
		deps := &fakeReactionDeps{localQuote: true}
		require.Equal(t, queue.Success().Status, processInboxReaction(deps, &user, args).Status)
		require.Empty(t, deps.responses, "the quote service decided whether it joins the shares collection")
		require.Equal(t, []string{"https://remote.example/users/alice"}, deps.signers, "the quote is bound to the signed sender the inbox recorded")
		require.Equal(t, []string{announce}, deps.newsItems)
	})
}

// TestUserLoadResult ends a task for a deleted User, and retries any other failure
func TestUserLoadResult(t *testing.T) {

	gone := userLoadResult(derp.NotFound("test", "deleted"), "abc")
	require.Equal(t, queue.Success().Status, gone.Status)
	require.Nil(t, gone.Error)

	other := userLoadResult(derp.Internal("test", "database down"), "abc")
	require.Equal(t, queue.Error(nil).Status, other.Status)
	require.Error(t, other.Error)
}
