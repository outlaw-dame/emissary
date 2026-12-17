// Package testserver boots a real server factory with one live domain on throwaway databases, for tests
// that need the whole stack (routes, transactions, services) and not a stub.
package testserver

import (
	"context"
	"embed"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/config"
	"github.com/EmissarySocial/emissary/internal/testmongo"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

// Connection is the local replica set that these tests use
const Connection = "mongodb://localhost:27017/?directConnection=true"

// storage keeps the server configuration in memory, so a test needs no config file
type storage struct {
	lock   sync.Mutex
	stored config.Config
}

func (storage *storage) Subscribe() <-chan config.Config {
	return make(chan config.Config)
}

func (storage *storage) Read() (config.Config, error) {
	storage.lock.Lock()
	defer storage.lock.Unlock()
	return storage.stored.Copy(), nil
}

func (storage *storage) Write(value config.Config) (config.Config, error) {
	storage.lock.Lock()
	defer storage.lock.Unlock()

	if value.Revision != storage.stored.Revision {
		return config.Config{}, derp.Conflict("testserver.storage.Write", "The configuration was changed")
	}

	stored := value.Copy()
	stored.Revision++
	storage.stored = stored

	return stored.Copy(), nil
}

func (storage *storage) Close() {}

// Server is a real server factory with one live domain, on throwaway databases
type Server struct {
	Server   *server.Factory
	Domain   *service.Factory
	Hostname string
}

// New boots a server with one domain on the local replica set.  It skips when there is no MongoDB to talk
// to, like the other integration tests in this repository, or fails when REQUIRE_MONGO=1.  The prefix
// names the throwaway databases.  The optional configure function adjusts the domain before it starts.
func New(t *testing.T, prefix string, configure func(*config.Domain)) Server {

	t.Helper()

	if testing.Short() {
		t.Skip("Skipping MongoDB integration test in -short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(Connection))

	if err != nil || client.Ping(ctx, readpref.Primary()) != nil {
		testmongo.Unavailable(t, "Skipping: no MongoDB at "+Connection)
	}

	suffix := primitive.NewObjectID().Hex()
	commonName := "emissary_" + prefix + "_common_" + suffix
	domainName := "emissary_" + prefix + "_" + suffix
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
	value.ActivityPubCache = map[string]string{"connectString": Connection, "database": commonName}
	value.AttachmentOriginals = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.AttachmentCache = map[string]string{"adapter": "FILE", "location": t.TempDir()}
	value.ExportCache = map[string]string{"adapter": "FILE", "location": t.TempDir()}

	domain := config.Domain{
		DomainID:      suffix,
		Hostname:      hostname,
		ConnectString: Connection,
		DatabaseName:  domainName,
		MasterKey:     config.NewMasterKey(),
	}

	if configure != nil {
		configure(&domain)
	}

	value.Domains.Put(domain)

	factory, err := server.NewFactory(&storage{stored: value}, value, make(chan config.Config), embed.FS{})
	require.NoError(t, err)

	live, err := factory.ByHostname(hostname)
	require.NoError(t, err)
	t.Cleanup(live.Close)

	// The domain upgrades its database and builds its indexes in the background, and an index build holds
	// collection locks that make a test's transaction time out.  queries.SyncDomainIndexes builds the Webhook
	// indexes last, and each build finishes before the next starts, so once both are listed every index is
	// ready, including the unique Following index that the follow endpoints depend on.
	hasIndexes := func(collection string, names ...string) bool {
		listContext, listCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer listCancel()

		cursor, listErr := client.Database(domainName).Collection(collection).Indexes().List(listContext)

		if listErr != nil {
			return false
		}

		var indexes []bson.M

		if cursor.All(listContext, &indexes) != nil {
			return false
		}

		found := map[string]bool{}

		for _, index := range indexes {
			if name, ok := index["name"].(string); ok {
				found[name] = true
			}
		}

		for _, name := range names {
			if !found[name] {
				return false
			}
		}

		return true
	}

	require.Eventually(t, func() bool {
		return hasIndexes("Following", "idx_Following_User_Profile_Unique") &&
			hasIndexes("Webhook", "idx_Webhook_Recycle", "idx_Webhook_Event")
	}, 60*time.Second, 200*time.Millisecond, "the domain never finished its upgrade")

	return Server{Server: factory, Domain: live, Hostname: hostname}
}
