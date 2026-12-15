package service

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// documentClient answers each address with a fixed document, the way a server answers for its own users.  The
// local users' documents are their real actor documents (User.GetJSONLD), so these tests check what a User
// publishes, not a copy of it.
type documentClient struct {
	documents map[string]mapof.Any
}

func (documentClient) SetRootClient(streams.Client) {}

func (client documentClient) Load(url string, _ ...any) (streams.Document, error) {

	if document, ok := client.documents[url]; ok {
		return streams.NewDocument(document), nil
	}

	return streams.NilDocument(), derp.NotFound("service.documentClient.Load", "No such document", url)
}

func (documentClient) Save(streams.Document) error { return nil }
func (documentClient) Delete(string) error         { return nil }

// localUser builds a local account at the given address
func localUser(profileURL string) model.User {
	user := model.NewUser()
	user.UserID = primitive.NewObjectID()
	user.ProfileURL = profileURL
	user.Username = "someone"
	return user
}

// onTheWire returns a User's actor document as another server reads it: encoded to JSON and decoded again
func onTheWire(t *testing.T, user model.User) mapof.Any {

	t.Helper()

	encoded, err := json.Marshal(user.GetJSONLD())
	require.NoError(t, err)

	result := mapof.NewAny()
	require.NoError(t, json.Unmarshal(encoded, &result))
	return result
}

const (
	localOld    = "https://local.example/@000000000000000000000001"
	localNew    = "https://local.example/@000000000000000000000002"
	remoteOld   = "https://remote.example/users/old"
	remoteNew   = "https://remote.example/users/new"
	localAttack = "https://local.example/@000000000000000000000003"
)

// TestVerifyMove_LocalAccounts pins that a Move to or from a local User is believed only when BOTH halves are
// published: the old account's `movedTo` and the new account's `alsoKnownAs`.  Each half is what User.GetJSONLD
// publishes for the stored fields, and one half alone moves nothing.
func TestVerifyMove_LocalAccounts(t *testing.T) {

	t.Run("RemoteOldToLocalNewThatListsIt", func(t *testing.T) {
		target := localUser(localNew)
		target.AlsoKnownAs = sliceof.String{remoteOld}

		client := documentClient{documents: map[string]mapof.Any{
			remoteOld: {"id": remoteOld, "type": "Person", "movedTo": localNew},
			localNew:  target.GetJSONLD(),
		}}

		moved, err := VerifyMove(client, remoteOld)
		require.NoError(t, err)
		require.Equal(t, localNew, moved)
	})

	t.Run("RemoteOldToLocalNewThatDoesNotListIt", func(t *testing.T) {
		target := localUser(localNew)

		client := documentClient{documents: map[string]mapof.Any{
			remoteOld: {"id": remoteOld, "type": "Person", "movedTo": localNew},
			localNew:  target.GetJSONLD(),
		}}

		_, err := VerifyMove(client, remoteOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.True(t, IsMoveNotAgreedYet(err))
	})

	t.Run("RemoteOldToLocalNewThatListsAnotherAccount", func(t *testing.T) {
		target := localUser(localNew)
		target.AlsoKnownAs = sliceof.String{"https://elsewhere.example/users/other"}

		client := documentClient{documents: map[string]mapof.Any{
			remoteOld: {"id": remoteOld, "type": "Person", "movedTo": localNew},
			localNew:  target.GetJSONLD(),
		}}

		_, err := VerifyMove(client, remoteOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("LocalNewListsOldButRemoteOldNeverMoved", func(t *testing.T) {
		target := localUser(localNew)
		target.AlsoKnownAs = sliceof.String{remoteOld}

		client := documentClient{documents: map[string]mapof.Any{
			remoteOld: {"id": remoteOld, "type": "Person"},
			localNew:  target.GetJSONLD(),
		}}

		_, err := VerifyMove(client, remoteOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("LocalOldToRemoteNewThatListsIt", func(t *testing.T) {
		old := localUser(localOld)
		old.MovedTo = remoteNew

		client := documentClient{documents: map[string]mapof.Any{
			localOld:  old.GetJSONLD(),
			remoteNew: {"id": remoteNew, "type": "Person", "alsoKnownAs": []string{localOld}},
		}}

		moved, err := VerifyMove(client, localOld)
		require.NoError(t, err)
		require.Equal(t, remoteNew, moved)

		// ResolveMove reads a local account's own record, and then checks the new account the same way
		moved, err = verifyMoveTarget(client, localOld, old.MovedTo)
		require.NoError(t, err)
		require.Equal(t, remoteNew, moved)
	})

	t.Run("LocalOldMovedButRemoteNewDoesNotList", func(t *testing.T) {
		old := localUser(localOld)
		old.MovedTo = remoteNew

		client := documentClient{documents: map[string]mapof.Any{
			localOld:  old.GetJSONLD(),
			remoteNew: {"id": remoteNew, "type": "Person"},
		}}

		_, err := VerifyMove(client, localOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("LocalToLocal", func(t *testing.T) {
		old := localUser(localOld)
		old.MovedTo = localNew
		target := localUser(localNew)
		target.AlsoKnownAs = sliceof.String{localOld}

		client := documentClient{documents: map[string]mapof.Any{localOld: old.GetJSONLD(), localNew: target.GetJSONLD()}}

		moved, err := VerifyMove(client, localOld)
		require.NoError(t, err)
		require.Equal(t, localNew, moved)

		// Only the new account listing the old one is not enough, and neither is only the old one moving
		old.MovedTo = ""
		client.documents[localOld] = old.GetJSONLD()
		_, err = VerifyMove(client, localOld)
		require.True(t, derp.IsForbidden(err), "%v", err)

		old.MovedTo = localNew
		target.AlsoKnownAs = nil
		client.documents[localOld] = old.GetJSONLD()
		client.documents[localNew] = target.GetJSONLD()
		_, err = VerifyMove(client, localOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})
}

// TestVerifyMove_AnAliasAloneHijacksNothing is the attack: an account lists a victim as an alias and hopes the
// victim's followers and Collection rows follow.  They do not, because the victim itself must say it moved there.
func TestVerifyMove_AnAliasAloneHijacksNothing(t *testing.T) {

	attacker := localUser(localAttack)
	attacker.AlsoKnownAs = sliceof.String{remoteOld, localOld}

	t.Run("VictimIsRemote", func(t *testing.T) {
		client := documentClient{documents: map[string]mapof.Any{
			remoteOld:   {"id": remoteOld, "type": "Person"},
			localAttack: attacker.GetJSONLD(),
		}}
		_, err := VerifyMove(client, remoteOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("VictimIsLocalAndNeverMoved", func(t *testing.T) {
		victim := localUser(localOld)

		client := documentClient{documents: map[string]mapof.Any{
			localOld:    victim.GetJSONLD(),
			localAttack: attacker.GetJSONLD(),
		}}
		_, err := VerifyMove(client, localOld)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("VictimMovedSomewhereElse", func(t *testing.T) {
		victim := localUser(localOld)
		victim.MovedTo = localNew
		target := localUser(localNew)
		target.AlsoKnownAs = sliceof.String{localOld}

		client := documentClient{documents: map[string]mapof.Any{
			localOld:    victim.GetJSONLD(),
			localNew:    target.GetJSONLD(),
			localAttack: attacker.GetJSONLD(),
		}}

		moved, err := VerifyMove(client, localOld)
		require.NoError(t, err)
		require.Equal(t, localNew, moved, "the account the victim named, never the one that listed it")
	})
}
