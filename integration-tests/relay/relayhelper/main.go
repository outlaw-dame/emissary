//go:build relaytest

// Command relayhelper runs a stand-in for buzzrelay and does the database work for run.sh.  The build
// tag keeps it out of `go build ./...` and `go test ./...`; run.sh builds it with `-tags relaytest`.
package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// main dispatches one subcommand, and exits 1 with a message on any failure
func main() {

	if len(os.Args) < 2 {
		fail("usage: relayhelper <command> [args...]")
	}

	command, args := os.Args[1], os.Args[2:]

	switch command {
	case "freeport":
		freePort()
	case "list-dbs":
		need(args, 1)
		listDBs(args[0])
	case "drop-db":
		need(args, 1)
		dropDB(args[0])
	case "relay":
		need(args, 2)
		runRelay(args[0], args[1])
	case "following":
		need(args, 2)
		printFollowing(args[0], args[1])
	case "age-following":
		need(args, 2)
		ageFollowing(args[0], args[1])
	case "enqueue-poll":
		need(args, 4)
		enqueuePoll(args[0], args[1], args[2], args[3])
	case "wait-newsfeed":
		need(args, 3)
		waitNewsFeed(args[0], args[1], seconds(args[2]))
	case "set-domain-data":
		need(args, 3)
		setDomainData(args[0], args[1], args[2])
	case "count-following":
		need(args, 2)
		countFollowing(args[0], args[1])
	case "relay-subscription":
		need(args, 2)
		printRelaySubscription(args[0], args[1])
	case "age-relay-subscription":
		need(args, 2)
		ageRelaySubscription(args[0], args[1])
	case "enqueue-task":
		need(args, 3)
		enqueueTask(args[0], args[1], args[2])
	case "wait-tag-item":
		need(args, 3)
		waitTagItem(args[0], args[1], seconds(args[2]))
	default:
		fail("unknown command: " + command)
	}
}

/******************************************
 * Process helpers
 ******************************************/

// fail prints the message to stderr and exits 1
func fail(message string) {
	fmt.Fprintln(os.Stderr, "relayhelper: "+message)
	os.Exit(1)
}

// need exits unless at least count arguments are present
func need(args []string, count int) {
	if len(args) < count {
		fail("expected " + strconv.Itoa(count) + " arguments")
	}
}

// seconds parses a timeout in whole seconds
func seconds(value string) time.Duration {
	result, err := strconv.Atoi(value)
	if err != nil {
		fail("invalid timeout: " + value)
	}
	return time.Duration(result) * time.Second
}

// freePort prints a TCP port that nothing is listening on
func freePort() {

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fail("finding a free port: " + err.Error())
	}

	defer listener.Close() //nolint:errcheck
	fmt.Println(listener.Addr().(*net.TCPAddr).Port)
}

/******************************************
 * MongoDB helpers
 ******************************************/

// connect opens a client to the test replica set, overridable with RELAY_MONGO_URI
func connect() (*mongo.Client, context.Context) {

	uri := os.Getenv("RELAY_MONGO_URI")
	if uri == "" {
		uri = "mongodb://127.0.0.1:27017/?directConnection=true"
	}

	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetServerSelectionTimeout(5*time.Second))

	if err != nil {
		fail("connecting to MongoDB: " + err.Error())
	}

	return client, ctx
}

// requirePrefix refuses any database this harness did not name
func requirePrefix(database string) {
	if !strings.HasPrefix(database, "relaytest_") {
		fail("refusing to touch a database outside the relaytest_ prefix: " + database)
	}
}

// listDBs prints every database whose name starts with prefix
func listDBs(prefix string) {

	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	names, err := client.ListDatabaseNames(ctx, bson.M{})
	if err != nil {
		fail("listing databases: " + err.Error())
	}

	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			fmt.Println(name)
		}
	}
}

// dropDB drops one database created by this harness
func dropDB(database string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	if err := client.Database(database).Drop(ctx); err != nil {
		fail("dropping " + database + ": " + err.Error())
	}
}

// loadFollowing returns the one Following record whose profileUrl is actorID
func loadFollowing(database string, actorID string) bson.M {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	result := bson.M{}
	if err := client.Database(database).Collection("Following").FindOne(ctx, bson.M{"profileUrl": actorID}).Decode(&result); err != nil {
		fail("loading the Following of " + actorID + ": " + err.Error())
	}

	return result
}

// printFollowing prints a Following record's id, user, status, and method on one line
func printFollowing(database string, actorID string) {
	following := loadFollowing(database, actorID)
	fmt.Println(following["_id"].(primitive.ObjectID).Hex(), following["userId"].(primitive.ObjectID).Hex(), following["status"], following["method"])
}

// ageFollowing makes a Following look as it does a day after it was followed, when its next poll is due
func ageFollowing(database string, actorID string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	dayAgo := time.Now().Add(-24 * time.Hour).Unix()
	update := bson.M{"$set": bson.M{"lastPolled": dayAgo, "nextPoll": dayAgo}}

	if _, err := client.Database(database).Collection("Following").UpdateOne(ctx, bson.M{"profileUrl": actorID}, update); err != nil {
		fail("aging the Following of " + actorID + ": " + err.Error())
	}
}

// enqueuePoll stores one PollFollowing-Record task, as the four-hourly PollFollowing-Index sweep would
func enqueuePoll(database string, hostname string, userID string, followingID string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	now := time.Now().Unix()
	task := bson.M{
		"taskId":      primitive.NewObjectID().Hex(),
		"name":        "PollFollowing-Record",
		"arguments":   bson.M{"hostname": hostname, "userId": userID, "followingId": followingID},
		"createDate":  now,
		"startDate":   now,
		"timeoutDate": 0,
		"priority":    10,
		"retryCount":  0,
		"retryMax":    0,
	}

	if _, err := client.Database(database).Collection("Queue").InsertOne(ctx, task); err != nil {
		fail("enqueueing a poll: " + err.Error())
	}
}

// waitNewsFeed waits until a NewsFeed item for url exists
func waitNewsFeed(database string, postURL string, timeout time.Duration) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if count, err := client.Database(database).Collection("NewsFeed").CountDocuments(ctx, bson.M{"url": postURL}); err == nil && count > 0 {
			return
		}
	}

	fail("no NewsFeed item for " + postURL)
}

// setDomainData writes one operational setting into the Domain record's data map.  The server's
// Domain watcher carries it into the cached record.
func setDomainData(database string, key string, value string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	update := bson.M{"$set": bson.M{"data." + key: value}}

	if _, err := client.Database(database).Collection("Domain").UpdateOne(ctx, bson.M{"_id": primitive.NilObjectID}, update); err != nil {
		fail("setting domain data " + key + ": " + err.Error())
	}
}

// countFollowing prints how many live Following records name actorID
func countFollowing(database string, actorID string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	count, err := client.Database(database).Collection("Following").CountDocuments(ctx, bson.M{"profileUrl": actorID, "deleteDate": 0})
	if err != nil {
		fail("counting Followings: " + err.Error())
	}

	fmt.Println(count)
}

// printRelaySubscription prints the state of the domain's subscription to a tag, or "none"
func printRelaySubscription(database string, value string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	result := bson.M{}
	if err := client.Database(database).Collection("RelaySubscription").FindOne(ctx, bson.M{"kind": "TAG", "value": value}).Decode(&result); err != nil {
		fmt.Println("none")
		return
	}

	fmt.Println(result["stateId"], result["relayActorId"])
}

// ageRelaySubscription makes a subscription's Follow look two hours old, so the sweep sends it again
func ageRelaySubscription(database string, value string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	update := bson.M{"$set": bson.M{"lastSentDate": time.Now().Add(-2 * time.Hour).Unix()}}

	if _, err := client.Database(database).Collection("RelaySubscription").UpdateOne(ctx, bson.M{"kind": "TAG", "value": value}, update); err != nil {
		fail("aging the subscription to " + value + ": " + err.Error())
	}
}

// enqueueTask stores one task for a domain, as the hourly batch would
func enqueueTask(database string, name string, hostname string) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	now := time.Now().Unix()
	task := bson.M{
		"taskId":      primitive.NewObjectID().Hex(),
		"name":        name,
		"arguments":   bson.M{"hostname": hostname},
		"createDate":  now,
		"startDate":   now,
		"timeoutDate": 0,
		"priority":    10,
		"retryCount":  0,
		"retryMax":    0,
	}

	if _, err := client.Database(database).Collection("Queue").InsertOne(ctx, task); err != nil {
		fail("enqueueing " + name + ": " + err.Error())
	}
}

// waitTagItem waits until a NewsFeed item for url exists that a followed hashtag brought, and prints
// its origin type, its origin URL, its followingId, and its matched tags
func waitTagItem(database string, postURL string, timeout time.Duration) {

	requirePrefix(database)
	client, ctx := connect()
	defer client.Disconnect(ctx) //nolint:errcheck

	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {

		result := bson.M{}
		if err := client.Database(database).Collection("NewsFeed").FindOne(ctx, bson.M{"url": postURL, "origin.type": "TAG"}).Decode(&result); err != nil {
			continue
		}

		origin, _ := result["origin"].(bson.M)
		fmt.Println(origin["type"], origin["url"], result["followingId"], result["matchedTags"])
		return
	}

	fail("no tag NewsFeed item for " + postURL)
}

/******************************************
 * buzzrelay stand-in
 *
 * Mirrors astro/buzzrelay (src/actor.rs, src/main.rs, src/relay.rs):
 * each actor is a Service whose inbox is its own id, with a shared
 * inbox at /instance/{host}.  A Follow is answered by ONE Accept,
 * POSTed to the follower's own inbox with a 5-second timeout, and
 * the follower is recorded only if that POST returns 2xx.  Posts
 * arrive as {type: Announce, actor: <relay actor>, object: <post
 * URI>, to: [Public]}, signed as "{actor}#key" over (request-target)
 * host date digest content-type.  With -lose-first-accept, the first
 * Accept to each follower is lost, as a timed-out delivery would be.
 ******************************************/

type relay struct {
	key        *rsa.PrivateKey
	publicPEM  string
	base       string
	loseFirst  bool
	mutex      sync.Mutex
	followers  map[string]map[string]bool // relay actor -> follower inboxes
	followsGot map[string]int             // relay actor -> Follow activities received
	accepts    map[string]int             // relay actor -> Accepts attempted
}

// runRelay serves the stand-in on address, with an origin server for the relayed posts at /origin
func runRelay(address string, mode string) {

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		fail("generating a key: " + err.Error())
	}

	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)

	r := &relay{
		key:        key,
		publicPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
		base:       "http://" + address,
		loseFirst:  (mode == "lose-first-accept"),
		followers:  map[string]map[string]bool{},
		followsGot: map[string]int{},
		accepts:    map[string]int{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/tag/{topic}", r.actor)
	mux.HandleFunc("/instance/{topic}", r.actor)
	mux.HandleFunc("/origin/notes/{n}", r.note)
	mux.HandleFunc("/origin/author", r.author)
	mux.HandleFunc("/control/state/{topic}", r.state)
	mux.HandleFunc("/control/relay/{topic}/{n}", r.relayPost)
	mux.HandleFunc("/api/v1/timelines/tag/{topic}", r.tagTimeline)

	log.Printf("relay listening at %s (%s)", r.base, mode)
	log.Fatal(http.ListenAndServe(address, mux))
}

// writeJSON answers with an ActivityStreams document
func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/activity+json")
	_ = json.NewEncoder(w).Encode(value)
}

// actor serves a relay actor on GET, and is that actor's inbox (or the shared inbox) on POST
func (r *relay) actor(w http.ResponseWriter, request *http.Request) {

	id := r.base + request.URL.Path

	if request.Method != http.MethodPost {
		writeJSON(w, map[string]any{
			"@context":          []string{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"},
			"type":              "Service",
			"id":                id,
			"name":              "#" + request.PathValue("topic"),
			"inbox":             id,
			"outbox":            id + "/outbox",
			"endpoints":         map[string]any{"sharedInbox": r.base + "/instance/" + strings.TrimPrefix(r.base, "http://")},
			"publicKey":         map[string]any{"id": id + "#key", "owner": id, "publicKeyPem": r.publicPEM},
			"preferredUsername": "tag-" + request.PathValue("topic"),
		})
		return
	}

	activity := map[string]any{}
	if err := json.NewDecoder(request.Body).Decode(&activity); err != nil {
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}

	// buzzrelay answers 202 to everything it does not act on
	if activity["type"] != "Follow" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// A shared inbox receives the real target in the Follow's object
	target := id
	if object, ok := activity["object"].(string); ok && strings.HasPrefix(object, r.base+"/") {
		target = object
	}

	r.mutex.Lock()
	r.followsGot[target]++
	r.mutex.Unlock()

	go r.accept(target, activity)
	w.WriteHeader(http.StatusAccepted)
}

// accept sends the single Accept for a Follow, and records the follower only if it was delivered
func (r *relay) accept(target string, follow map[string]any) {

	followerID, _ := follow["actor"].(string)
	follower, err := r.fetch(followerID, target+"#key")

	if err != nil {
		log.Printf("relay: bad actor %s: %v", followerID, err)
		return
	}

	inbox, _ := follow["actor"].(string)
	if value, ok := follower["inbox"].(string); ok {
		inbox = value
	}

	r.mutex.Lock()
	r.accepts[target]++
	lost := r.loseFirst && (r.accepts[target] == 1)
	r.mutex.Unlock()

	if lost {
		log.Printf("relay: the Accept for %s to %s was lost", target, inbox)
		return
	}

	status := r.post(inbox, target+"#key", map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"type":     "Accept",
		"id":       r.base + "/activity/accept/" + url.QueryEscape(target) + "/" + url.QueryEscape(inbox),
		"actor":    target,
		"to":       followerID,
		"object":   follow,
	})

	log.Printf("relay: Accept for %s to %s answered %d", target, inbox, status)

	if status >= 200 && status < 300 {
		r.mutex.Lock()
		if r.followers[target] == nil {
			r.followers[target] = map[string]bool{}
		}
		r.followers[target][inbox] = true
		r.mutex.Unlock()
	}
}

// state prints "follows accepts followers" for one tag actor
func (r *relay) state(w http.ResponseWriter, request *http.Request) {
	target := r.base + "/tag/" + request.PathValue("topic")
	r.mutex.Lock()
	defer r.mutex.Unlock()
	_, _ = fmt.Fprintln(w, r.followsGot[target], r.accepts[target], len(r.followers[target]))
}

// relayPost announces one origin post to every recorded follower of a tag actor, as relay.rs does
func (r *relay) relayPost(w http.ResponseWriter, request *http.Request) {

	actor := r.base + "/tag/" + request.PathValue("topic")
	post := r.base + "/origin/notes/" + request.PathValue("n")

	r.mutex.Lock()
	inboxes := make([]string, 0)
	for inbox := range r.followers[actor] {
		inboxes = append(inboxes, inbox)
	}
	r.mutex.Unlock()

	for _, inbox := range inboxes {
		status := r.post(inbox, actor+"#key", map[string]any{
			"@context":  "https://www.w3.org/ns/activitystreams",
			"type":      "Announce",
			"id":        r.base + "/announce/" + url.QueryEscape(post),
			"actor":     actor,
			"published": time.Now().UTC().Format(time.RFC3339),
			"to":        []string{"https://www.w3.org/ns/activitystreams#Public"},
			"object":    post,
		})
		_, _ = fmt.Fprintln(w, inbox, status)
	}

	if len(inboxes) == 0 {
		_, _ = fmt.Fprintln(w, "no followers")
	}
}

// note serves a relayed post from its origin server
func (r *relay) note(w http.ResponseWriter, request *http.Request) {
	id := r.base + request.URL.Path
	writeJSON(w, map[string]any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"type":         "Note",
		"id":           id,
		"url":          id,
		"attributedTo": r.base + "/origin/author",
		"content":      "<p>Relayed post " + request.PathValue("n") + "</p>",
		"published":    time.Now().UTC().Format(time.RFC3339),
		"to":           []string{"https://www.w3.org/ns/activitystreams#Public"},
		"tag": []map[string]any{
			{"type": "Hashtag", "name": "#fediverse", "href": r.base + "/origin/tags/fediverse"},
			{"type": "Hashtag", "name": "#Emissary", "href": r.base + "/origin/tags/emissary"},
		},
	})
}

// tagTimeline stands in for a Mastodon server's public tag timeline (GET /api/v1/timelines/tag/{tag}),
// which a newly followed tag is backfilled from: one recent public post
func (r *relay) tagTimeline(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode([]map[string]any{{
		"uri":        r.base + "/origin/notes/backfill-" + request.PathValue("topic"),
		"visibility": "public",
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"reblog":     nil,
	}})
}

// author serves the relayed post's author
func (r *relay) author(w http.ResponseWriter, request *http.Request) {
	id := r.base + request.URL.Path
	writeJSON(w, map[string]any{
		"@context":          "https://www.w3.org/ns/activitystreams",
		"type":              "Person",
		"id":                id,
		"preferredUsername": "author",
		"inbox":             id + "/inbox",
		"outbox":            id + "/outbox",
	})
}

// sign adds a draft-cavage HTTP Signature, as buzzrelay's sigh crate writes it
func (r *relay) sign(request *http.Request, body []byte, keyID string) {

	sum := sha256.Sum256(body)
	request.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	request.Header.Set("Digest", "SHA-256="+base64.StdEncoding.EncodeToString(sum[:]))
	request.Header.Set("Content-Type", "application/activity+json")

	plaintext := strings.Join([]string{
		"(request-target): " + strings.ToLower(request.Method) + " " + request.URL.RequestURI(),
		"host: " + request.URL.Host,
		"date: " + request.Header.Get("Date"),
		"digest: " + request.Header.Get("Digest"),
		"content-type: " + request.Header.Get("Content-Type"),
	}, "\n")

	hash := sha256.Sum256([]byte(plaintext))
	signature, err := rsa.SignPKCS1v15(rand.Reader, r.key, crypto.SHA256, hash[:])
	if err != nil {
		fail("signing: " + err.Error())
	}

	request.Header.Set("Signature", fmt.Sprintf(`keyId="%s",algorithm="rsa-sha256",headers="(request-target) host date digest content-type",signature="%s"`,
		keyID, base64.StdEncoding.EncodeToString(signature)))
}

// post delivers a signed activity with buzzrelay's 5-second timeout, and returns the status (0 on failure)
func (r *relay) post(inbox string, keyID string, activity map[string]any) int {

	body, _ := json.Marshal(activity)
	request, err := http.NewRequest(http.MethodPost, inbox, bytes.NewReader(body))
	if err != nil {
		return 0
	}

	r.sign(request, body, keyID)
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		log.Printf("relay: POST %s: %v", inbox, err)
		return 0
	}

	defer response.Body.Close() //nolint:errcheck
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// fetch loads an actor with a signed GET, as buzzrelay's authorized_fetch does
func (r *relay) fetch(actorID string, keyID string) (map[string]any, error) {

	request, err := http.NewRequest(http.MethodGet, actorID, nil)
	if err != nil {
		return nil, err
	}

	r.sign(request, nil, keyID)
	request.Header.Set("Accept", "application/activity+json")

	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return nil, err
	}

	defer response.Body.Close() //nolint:errcheck

	if response.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s answered %d", actorID, response.StatusCode)
	}

	result := map[string]any{}

	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return nil, err
	}

	// buzzrelay parses "icon" into a struct, so an actor whose icon is a bare URL is invalid to it
	if icon, exists := result["icon"]; exists && icon != nil {
		if _, ok := icon.(map[string]any); !ok {
			return nil, fmt.Errorf("actor %s has an icon that is not an object", actorID)
		}
	}

	return result, nil
}
