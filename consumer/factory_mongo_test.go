package consumer_test

import (
	"context"
	"embed"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/config"
	"github.com/EmissarySocial/emissary/consumer"
	"github.com/EmissarySocial/emissary/internal/testmongo"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

// These tests run consumer tasks against a real domain factory on throwaway databases, because the call sites
// they pin (what RuleCleanup hands to the saved Collection service, what SavedCollectionIndex does with the
// switch off, what ReceiveActivityPubMove does with a Move) only exist when the whole factory is wired.  They
// live in package consumer_test because the server package imports consumer.

const factoryTestConnection = "mongodb://localhost:27017/?directConnection=true"

// factoryTestStorage keeps the server configuration in memory, so a test needs no config file
type factoryTestStorage struct {
	lock   sync.Mutex
	stored config.Config
}

func (storage *factoryTestStorage) Subscribe() <-chan config.Config {
	return make(chan config.Config)
}

func (storage *factoryTestStorage) Read() (config.Config, error) {
	storage.lock.Lock()
	defer storage.lock.Unlock()
	return storage.stored.Copy(), nil
}

func (storage *factoryTestStorage) Write(value config.Config) (config.Config, error) {
	storage.lock.Lock()
	defer storage.lock.Unlock()

	if value.Revision != storage.stored.Revision {
		return config.Config{}, derp.Conflict("factoryTestStorage.Write", "The configuration was changed")
	}

	stored := value.Copy()
	stored.Revision++
	storage.stored = stored

	return stored.Copy(), nil
}

func (storage *factoryTestStorage) Close() {}

// factoryTest is a real domain factory on throwaway databases, with a direct handle on the domain's database
// for seeding rows and for reading back what a task did
type factoryTest struct {
	t        *testing.T
	domain   *service.Factory
	database *mongo.Database
	cache    *mongo.Database // the shared ActivityPub document cache
}

// newFactoryTest boots a server with one domain on the local replica set.  It skips when there is no MongoDB,
// or fails when REQUIRE_MONGO=1, like the other integration tests in this repository.
func newFactoryTest(t *testing.T) *factoryTest {

	t.Helper()

	if testing.Short() {
		t.Skip("Skipping MongoDB integration test in -short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(factoryTestConnection))

	if err != nil || client.Ping(ctx, readpref.Primary()) != nil {
		testmongo.Unavailable(t, "Skipping: no MongoDB at "+factoryTestConnection)
	}

	suffix := primitive.NewObjectID().Hex()
	commonName := "emissary_consumertest_common_" + suffix
	domainName := "emissary_consumertest_" + suffix
	hostname := "localhost" // a local hostname lets this server load actors from loopback test servers

	t.Cleanup(func() {
		dropContext, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = client.Database(commonName).Drop(dropContext)
		_ = client.Database(domainName).Drop(dropContext)
		_ = client.Disconnect(dropContext)
	})

	value := config.DefaultConfig()
	value.Templates = nil
	value.ActivityPubCache = map[string]string{"connectString": factoryTestConnection, "database": commonName}
	value.AttachmentOriginals = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.AttachmentCache = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.ExportCache = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.Domains.Put(config.Domain{
		DomainID:      suffix,
		Hostname:      hostname,
		ConnectString: factoryTestConnection,
		DatabaseName:  domainName,
		MasterKey:     config.NewMasterKey(),
	})

	factory, err := server.NewFactory(&factoryTestStorage{stored: value}, value, make(chan config.Config), embed.FS{})
	require.NoError(t, err)

	domain, err := factory.ByHostname(hostname)
	require.NoError(t, err)
	t.Cleanup(domain.Close)

	// The domain builds its indexes in the background, ending with the Following index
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

	return &factoryTest{t: t, domain: domain, database: client.Database(domainName), cache: client.Database(commonName)}
}

// spooledSession opens a session whose post-commit tasks are kept instead of queued, so a test can read what a
// task asked for without a worker running it
func (test *factoryTest) spooledSession() (data.Session, *postcommit.Tasks) {

	test.t.Helper()

	spool := postcommit.NewTasks()
	session, err := test.domain.Server().Session(postcommit.WithContext(context.Background(), spool))
	require.NoError(test.t, err)

	test.t.Cleanup(session.Close)
	return session, spool
}

// insert adds one row to a collection of the domain's database
func (test *factoryTest) insert(collection string, document bson.M) {
	test.t.Helper()
	_, err := test.database.Collection(collection).InsertOne(context.Background(), document)
	require.NoError(test.t, err)
}

// user adds a public publication or an ordinary account, and returns its id and its profile URL
func (test *factoryTest) user(name string, accountType string) (primitive.ObjectID, string) {

	test.t.Helper()

	userID := primitive.NewObjectID()
	profileURL := "https://localhost/@" + name

	test.insert("User", bson.M{
		"_id": userID, "username": name, "displayName": name, "profileUrl": profileURL,
		"accountType": accountType, "isPublic": true, "deleteDate": 0,
	})

	return userID, profileURL
}

// save has a User save an owner's Collection
func (test *factoryTest) save(userID primitive.ObjectID, ownerID primitive.ObjectID) {
	test.t.Helper()
	test.insert("SavedCollection", bson.M{"_id": primitive.NewObjectID(), "userId": userID, "collectionId": ownerID.Hex(), "createDate": 1})
}

// feature lists a remote account on an owner's list, with its consent and a stored profile
func (test *factoryTest) feature(ownerID primitive.ObjectID, actorID string) {

	test.t.Helper()

	test.insert("Recommendation", bson.M{
		"_id": primitive.NewObjectID(), "userId": ownerID, "actorId": actorID, "rank": 1, "removedDate": 0, "createDate": 1, "deleteDate": 0,
		"featureState": model.FeatureStateAuthorized, "featureAuthorization": "https://remote.example/stamps/" + primitive.NewObjectID().Hex(),
	})

	test.insert("RemoteProfile", bson.M{"_id": primitive.NewObjectID(), "actorId": actorID, "fetchedDate": 1, "deleteDate": 0})
}

// post puts a post in a User's feed.  A Collection's copy names the Collection and carries the COLLECTION origin
// that the cleanup looks for; any other post comes from a followed account.
func (test *factoryTest) post(userID primitive.ObjectID, url string, authorURL string, collectionIDs ...string) {

	test.t.Helper()

	document := bson.M{
		"_id": primitive.NewObjectID(), "userId": userID, "url": url, "deleteDate": 0,
		"origin": bson.M{"type": model.OriginTypePrimary, "url": authorURL},
	}

	if len(collectionIDs) > 0 {
		document["origin"] = bson.M{"type": model.OriginTypeCollection, "url": authorURL}
		document["collectionIds"] = collectionIDs
	}

	test.insert("NewsFeed", document)
}

// live returns the URLs of a User's posts that are not deleted
func (test *factoryTest) live(userID primitive.ObjectID) []string {

	test.t.Helper()

	cursor, err := test.database.Collection("NewsFeed").Find(context.Background(), bson.M{"userId": userID, "deleteDate": 0})
	require.NoError(test.t, err)

	var rows []struct {
		URL string `bson:"url"`
	}

	require.NoError(test.t, cursor.All(context.Background(), &rows))

	result := make([]string, 0, len(rows))

	for _, row := range rows {
		result = append(result, row.URL)
	}

	return result
}

// setReaderSwitch writes the domain's saved Collection reader setting through the Domain service, so the
// cached record the reader reads is the one that changes
func (test *factoryTest) setReaderSwitch(value string) {

	test.t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(test.t, err)
	defer cancel()

	domainService := test.domain.Domain()
	writable := model.NewWritableDomain()
	require.NoError(test.t, domainService.Load(session, &writable))

	if writable.Data == nil {
		writable.Data = mapof.NewString()
	}

	writable.Data[model.DomainDataSavedCollectionReader] = value
	require.NoError(test.t, domainService.Save(session, &writable, "test"))
}

// remoteServer serves actor documents on a loopback address this server is allowed to read.  The documents
// come from a function because they name the server's own address, which is not known until it is running.
func remoteServer(t *testing.T, document func(baseURL string, path string) (string, bool)) *httptest.Server {

	t.Helper()

	var remote *httptest.Server

	remote = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {

		body, found := document(remote.URL, request.URL.Path)

		if !found {
			http.NotFound(writer, request)
			return
		}

		writer.Header().Set("Content-Type", "application/activity+json")
		_, _ = writer.Write([]byte(body))
	}))

	t.Cleanup(remote.Close)
	return remote
}

/******************************************
 * RuleCleanup
 ******************************************/

// TestRuleCleanup_BlockRemovesTheBlockedSaversCopies has an owner block one of the Users who saved their
// Collection.  That User's copies of the owner's Collection posts go, and nothing else does: not another saver's
// copies, and not the blocked User's posts that came another way or through another Collection.  Taking the
// RemoveBlockedSavers call out of RuleCleanup makes this fail.
func TestRuleCleanup_BlockRemovesTheBlockedSaversCopies(t *testing.T) {

	test := newFactoryTest(t)

	owner, _ := test.user("paper", model.AccountTypeWriter)
	other, _ := test.user("other", model.AccountTypeWriter)
	blocked, blockedURL := test.user("blocked", model.AccountTypeStandard)
	bystander, _ := test.user("bystander", model.AccountTypeStandard)
	test.save(blocked, owner)
	test.save(blocked, other)
	test.save(bystander, owner)

	const alice = "https://remote.example/users/alice"

	collection := owner.Hex()

	for _, saver := range []primitive.ObjectID{blocked, bystander} {
		test.post(saver, "https://remote.example/users/alice/posts/1", alice, collection)
		test.post(saver, "https://remote.example/users/alice/posts/2", alice, collection)
	}

	test.post(blocked, "https://remote.example/users/alice/posts/followed", alice)
	test.post(blocked, "https://remote.example/users/alice/posts/other", alice, other.Hex())

	args := func(extra map[string]any) map[string]any {
		result := map[string]any{"userId": owner.Hex(), "matchKey": model.ActorMatchKeys(blockedURL)[0]}

		for key, value := range extra {
			result[key] = value
		}

		return result
	}

	session, _ := test.spooledSession()

	// A MUTE (the newsfeed purge only) does not reach the saved Collection posts
	result := consumer.RuleCleanup(test.domain, session, args(map[string]any{"purgeNewsfeed": true}))
	require.NoError(t, result.Error)
	require.Len(t, test.live(blocked), 4, "a mute leaves the Collection's copies")

	// A BLOCK takes the blocked saver's copies, and only theirs
	result = consumer.RuleCleanup(test.domain, session, args(map[string]any{"purgeAll": true}))
	require.NoError(t, result.Error)

	require.ElementsMatch(t, []string{
		"https://remote.example/users/alice/posts/followed",
		"https://remote.example/users/alice/posts/other",
	}, test.live(blocked), "the copies the owner's Collection brought are gone; the rest stay")

	require.Len(t, test.live(bystander), 2, "another saver of the same Collection keeps theirs")

	// The saves themselves stay, as they do for every other block
	saves, err := test.database.Collection("SavedCollection").CountDocuments(context.Background(), bson.M{"userId": blocked})
	require.NoError(t, err)
	require.Equal(t, int64(2), saves)

	// Running it again changes nothing
	result = consumer.RuleCleanup(test.domain, session, args(map[string]any{"purgeAll": true}))
	require.NoError(t, result.Error)
	require.Len(t, test.live(blocked), 2)
	require.Len(t, test.live(bystander), 2)
}
