package mastodon

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/config"
	"github.com/EmissarySocial/emissary/internal/testmongo"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/toot/txn"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

const followTestConnection = "mongodb://localhost:27017/?directConnection=true"

// followTestStorage keeps the server configuration in memory, so a test needs no config file
type followTestStorage struct {
	lock   sync.Mutex
	stored config.Config
}

func (storage *followTestStorage) Subscribe() <-chan config.Config {
	return make(chan config.Config)
}

func (storage *followTestStorage) Read() (config.Config, error) {
	storage.lock.Lock()
	defer storage.lock.Unlock()
	return storage.stored.Copy(), nil
}

func (storage *followTestStorage) Write(value config.Config) (config.Config, error) {
	storage.lock.Lock()
	defer storage.lock.Unlock()

	if value.Revision != storage.stored.Revision {
		return config.Config{}, derp.Conflict("followTestStorage.Write", "The configuration was changed")
	}

	stored := value.Copy()
	stored.Revision++
	storage.stored = stored

	return stored.Copy(), nil
}

func (storage *followTestStorage) Close() {}

// followTestServer is a real server factory with one live domain, on throwaway databases
type followTestServer struct {
	server   *server.Factory
	domain   *service.Factory
	hostname string
}

// newFollowTestServer boots a server with one domain on the local replica set.  It skips when there is
// no MongoDB to talk to, like the other integration tests in this repository.
func newFollowTestServer(t *testing.T) followTestServer {

	t.Helper()

	if testing.Short() {
		t.Skip("Skipping MongoDB integration test in -short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(followTestConnection))

	if err != nil || client.Ping(ctx, readpref.Primary()) != nil {
		testmongo.Unavailable(t, "Skipping: no MongoDB at "+followTestConnection)
	}

	suffix := primitive.NewObjectID().Hex()
	commonName := "emissary_followtest_common_" + suffix
	domainName := "emissary_followtest_" + suffix
	hostname := "localhost" // a local hostname lets this server load the actor from a loopback test server

	t.Cleanup(func() {
		dropContext, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = client.Database(commonName).Drop(dropContext)
		_ = client.Database(domainName).Drop(dropContext)
		_ = client.Disconnect(dropContext)
	})

	value := config.DefaultConfig()
	value.Templates = nil
	value.ActivityPubCache = map[string]string{"connectString": followTestConnection, "database": commonName}
	value.AttachmentOriginals = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.AttachmentCache = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.ExportCache = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.Domains.Put(config.Domain{
		DomainID:      suffix,
		Hostname:      hostname,
		ConnectString: followTestConnection,
		DatabaseName:  domainName,
		MasterKey:     config.NewMasterKey(),
	})

	factory, err := server.NewFactory(&followTestStorage{stored: value}, value, make(chan config.Config), embed.FS{})
	require.NoError(t, err)

	domain, err := factory.ByHostname(hostname)
	require.NoError(t, err)
	t.Cleanup(domain.Close)

	// The domain upgrades its database and builds its indexes in the background.  The last step is the
	// index sync, so a Following index is the sign that everything is ready, and the unique one is the
	// index that the follow endpoints depend on.
	require.Eventually(t, func() bool {
		listContext, listCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer listCancel()

		cursor, listErr := client.Database(domainName).Collection("Following").Indexes().List(listContext)

		if listErr != nil {
			return false
		}

		var indexes []bson.M

		if cursor.All(listContext, &indexes) != nil {
			return false
		}

		for _, index := range indexes {
			if index["name"] == "idx_Following_User_Profile_Unique" {
				return true
			}
		}

		return false
	}, 60*time.Second, 200*time.Millisecond, "the domain never finished its upgrade")

	return followTestServer{server: factory, domain: domain, hostname: hostname}
}

// newFollowTestUser saves a local User, which is who a Mastodon token belongs to
func (test followTestServer) newUser(t *testing.T, username string) model.Authorization {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	user := model.NewUser()
	user.Username = username
	user.DisplayName = username
	user.EmailAddress = username + "@example.test"
	require.NoError(t, test.domain.User().Save(session, &user, "test"))

	// A follow lands in the User's first Folder.  The default folders come from a theme, and this
	// server has none loaded, so the test makes one.
	folder := model.NewFolder()
	folder.UserID = user.UserID
	require.NoError(t, test.domain.Folder().Save(session, &folder, "test"))

	return model.Authorization{UserID: user.UserID}
}

// remoteActor starts a minimal ActivityPub actor, and returns its URL.  It never accepts anything.
func remoteActor(t *testing.T) string {

	t.Helper()

	var actorURL string

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/activity+json")

		if request.Method != http.MethodGet {
			writer.WriteHeader(http.StatusAccepted)
			return
		}

		_ = json.NewEncoder(writer).Encode(map[string]any{
			"@context":          "https://www.w3.org/ns/activitystreams",
			"id":                actorURL,
			"type":              "Person",
			"preferredUsername": "locked",
			"name":              "Locked Account",
			"inbox":             actorURL + "/inbox",
			"outbox":            actorURL + "/outbox",
		})
	}))

	t.Cleanup(remote.Close)
	actorURL = remote.URL + "/users/locked"

	return actorURL
}

// followingsOf lists every Following the User has, deleted or not
func (test followTestServer) followingsOf(t *testing.T, userID primitive.ObjectID) []model.Following {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	var result []model.Following

	iterator, err := test.domain.Following().RangeByUserID(session, userID)
	require.NoError(t, err)

	for following := range iterator {
		result = append(result, following)
	}

	return result
}

// TestPostAccount_Follow_Unfollow runs the follow and unfollow endpoints against a real domain
func TestPostAccount_Follow_Unfollow(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")
	actor := remoteActor(t)

	follow := PostAccount_Follow(test.server)
	unfollow := PostAccount_Unfollow(test.server)

	// Alice follows the remote actor, and the request stays pending
	relationship, err := follow(alice, txn.PostAccount_Follow{ID: actor, Host: test.hostname})
	require.NoError(t, err)
	require.True(t, relationship.Requested)
	require.False(t, relationship.Following)

	aliceFollowings := test.followingsOf(t, alice.UserID)
	require.Len(t, aliceFollowings, 1)
	require.Equal(t, alice.UserID, aliceFollowings[0].UserID)

	// Following again changes nothing
	relationship, err = follow(alice, txn.PostAccount_Follow{ID: actor, Host: test.hostname})
	require.NoError(t, err)
	require.True(t, relationship.Requested)
	require.Len(t, test.followingsOf(t, alice.UserID), 1)
	require.Equal(t, aliceFollowings[0].FollowingID, test.followingsOf(t, alice.UserID)[0].FollowingID)

	// Bob has no follow of his own, so his unfollow touches nothing of Alice's
	relationship, err = unfollow(bob, txn.PostAccount_Unfollow{ID: actor, Host: test.hostname})
	require.NoError(t, err)
	require.False(t, relationship.Requested)
	require.Len(t, test.followingsOf(t, alice.UserID), 1)

	// A Following ID is not an account, whoever sends it
	_, err = unfollow(bob, txn.PostAccount_Unfollow{ID: aliceFollowings[0].FollowingID.Hex(), Host: test.hostname})
	require.Error(t, err)
	_, err = unfollow(alice, txn.PostAccount_Unfollow{ID: aliceFollowings[0].FollowingID.Hex(), Host: test.hostname})
	require.Error(t, err)
	require.Len(t, test.followingsOf(t, alice.UserID), 1)

	// Bob follows the same actor.  It is a second, separate record
	_, err = follow(bob, txn.PostAccount_Follow{ID: actor, Host: test.hostname})
	require.NoError(t, err)
	bobFollowings := test.followingsOf(t, bob.UserID)
	require.Len(t, bobFollowings, 1)
	require.NotEqual(t, aliceFollowings[0].FollowingID, bobFollowings[0].FollowingID)

	// Alice unfollows.  Her record goes, and Bob's stays
	relationship, err = unfollow(alice, txn.PostAccount_Unfollow{ID: actor, Host: test.hostname})
	require.NoError(t, err)
	require.False(t, relationship.Requested)
	require.False(t, relationship.Following)
	require.Empty(t, test.followingsOf(t, alice.UserID))
	require.Len(t, test.followingsOf(t, bob.UserID), 1)

	// Unfollowing again is not an error
	_, err = unfollow(alice, txn.PostAccount_Unfollow{ID: actor, Host: test.hostname})
	require.NoError(t, err)
}
