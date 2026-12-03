package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestSuggestion_ViewerExclusions names the accounts a viewer blocks or mutes, and the local accounts that block
// the viewer, by the rules starter packs use.  It runs against the local replica set and skips without it.
func TestSuggestion_ViewerExclusions(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	now := time.Now()

	local := func(username string) string { return suggestionTestHost + "/@" + username }
	remote := func(username string) string { return "https://remote.example/users/" + username }

	addUser := func(username string) primitive.ObjectID {
		userID := primitive.NewObjectID()
		_, err := database.Collection("User").InsertOne(ctx, bson.M{
			"_id": userID, "username": username, "displayName": username, "profileUrl": local(username),
			"isPublic": true, "deleteDate": 0,
		})
		require.NoError(t, err)
		return userID
	}

	rule := func(ownerID primitive.ObjectID, action string, actorID string) {
		_, err := database.Collection("Rule").InsertOne(ctx, bson.M{
			"_id": primitive.NewObjectID(), "userId": ownerID, "type": model.RuleTypeActor, "action": action,
			"trigger": actorID, "matchKey": model.RuleMatchKey(model.RuleTypeActor, actorID), "expireDate": 0, "deleteDate": 0,
		})
		require.NoError(t, err)
	}

	viewerID := addUser("viewer")
	ownerID := addUser("owner")
	blockerID := addUser("blocker")
	friendID := addUser("friend")

	rule(viewerID, model.RuleActionBlock, remote("blocked"))
	rule(viewerID, model.RuleActionMute, remote("muted"))
	rule(blockerID, model.RuleActionBlock, local("viewer"))
	rule(ownerID, model.RuleActionBlock, local("viewer"))

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := newSuggestionTestService(nil)

	viewer := model.NewUser()
	require.NoError(t, service.userService.LoadByID(session, viewerID, &viewer))

	candidates := []model.SuggestionCandidate{
		{ActorID: local("owner"), LocalUserID: ownerID},
		{ActorID: local("blocker"), LocalUserID: blockerID},
		{ActorID: local("friend"), LocalUserID: friendID},
		{ActorID: remote("blocked")},
		{ActorID: remote("muted")},
		{ActorID: remote("fine")},
	}

	filtered, blocking, err := service.ViewerExclusions(session, &viewer, candidates, now)
	require.NoError(t, err)

	require.Equal(t, map[string]bool{remote("blocked"): true, remote("muted"): true}, filtered, "what the viewer blocks or mutes")
	require.Equal(t, map[string]bool{local("owner"): true, local("blocker"): true}, blocking, "the local accounts that block the viewer")

	// Someone nobody blocks sees everyone
	other := model.NewUser()
	other.UserID = primitive.NewObjectID()
	other.ProfileURL = local("someone-else")

	filtered, blocking, err = service.ViewerExclusions(session, &other, candidates, now)
	require.NoError(t, err)
	require.Empty(t, filtered)
	require.Empty(t, blocking)
}
