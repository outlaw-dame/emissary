package service

/******************************************
 * Conversation contexts (FEP-7888, FEP-f228)
 *
 * These tests run against in-memory fakes that understand the
 * criteria and the "_id" sort the context code uses, so they
 * run everywhere.  The replica-set tests at the end repeat the
 * order and the concurrency claims against a real MongoDB, and
 * skip when none is reachable.
 ******************************************/

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/collection"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/sliceof"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const contextTestHost = "https://local.example"

/******************************************
 * Fakes
 ******************************************/

// contextCollectionStore is an in-memory "Collection" collection that loads by _id, userId,
// parentId, and collectionType, and records every whole-document save
type contextCollectionStore struct {
	records []*model.Collection
	saves   int
}

func (c *contextCollectionStore) Context() context.Context { return context.Background() }

func (c *contextCollectionStore) Count(criteria exp.Expression, _ ...option.Option) (int64, error) {
	var count int64
	for _, record := range c.records {
		if matchContextCollection(criteria, record) {
			count++
		}
	}
	return count, nil
}

func (c *contextCollectionStore) Query(any, exp.Expression, ...option.Option) error {
	return derp.NotFound("test", "unused")
}

func (c *contextCollectionStore) Iterator(exp.Expression, ...option.Option) (data.Iterator, error) {
	return nil, derp.NotFound("test", "unused")
}

func (c *contextCollectionStore) Load(criteria exp.Expression, target data.Object, _ ...option.Option) error {
	for _, record := range c.records {
		if matchContextCollection(criteria, record) {
			*(target.(*model.Collection)) = *record
			return nil
		}
	}
	return derp.NotFound("test", "not found")
}

func (c *contextCollectionStore) Save(object data.Object, _ string) error {
	record := *(object.(*model.Collection))
	c.saves++
	for index, existing := range c.records {
		if existing.CollectionID == record.CollectionID {
			c.records[index] = &record
			return nil
		}
	}
	c.records = append(c.records, &record)
	return nil
}

func (c *contextCollectionStore) Delete(data.Object, string) error { return nil }

func (c *contextCollectionStore) HardDelete(criteria exp.Expression) error {
	c.records = slices.DeleteFunc(c.records, func(record *model.Collection) bool {
		return matchContextCollection(criteria, record)
	})
	return nil
}

// matchContextCollection matches the equality criteria the Collection service builds
func matchContextCollection(criteria exp.Expression, record *model.Collection) bool {
	return criteria.Match(func(predicate exp.Predicate) bool {
		if predicate.Operator != exp.OperatorEqual {
			return false
		}
		switch predicate.Field {
		case "_id":
			return predicate.Value == record.CollectionID
		case "userId":
			return predicate.Value == record.UserID
		case "parentId":
			return predicate.Value == record.ParentID
		case "collectionType":
			return predicate.Value == record.CollectionType
		case "deleteDate":
			return int64(predicate.Value.(int)) == record.DeleteDate
		}
		return false
	})
}

// orderedItemStore is an in-memory "CollectionItem" collection that pages by "_id" in either
// direction, the way MongoDB answers the context iterator
type orderedItemStore struct {
	records []*model.CollectionItem
}

func (c *orderedItemStore) Context() context.Context { return context.Background() }

func (c *orderedItemStore) Count(criteria exp.Expression, _ ...option.Option) (int64, error) {
	return int64(len(c.matching(criteria))), nil
}

func (c *orderedItemStore) Query(any, exp.Expression, ...option.Option) error {
	return derp.NotFound("test", "unused")
}

func (c *orderedItemStore) Iterator(criteria exp.Expression, options ...option.Option) (data.Iterator, error) {

	result := c.matching(criteria)

	for _, opt := range options {
		if sortOption, ok := opt.(option.SortOption); ok && sortOption.FieldName == "_id" {
			slices.SortFunc(result, func(a, b *model.CollectionItem) int {
				if sortOption.IsDescending() {
					return compareObjectIDs(b.CollectionItemID, a.CollectionItemID)
				}
				return compareObjectIDs(a.CollectionItemID, b.CollectionItemID)
			})
		}
	}

	return &sliceIterator{records: result}, nil
}

func (c *orderedItemStore) Load(criteria exp.Expression, target data.Object, _ ...option.Option) error {
	if result := c.matching(criteria); len(result) > 0 {
		*(target.(*model.CollectionItem)) = *result[0]
		return nil
	}
	return derp.NotFound("test", "not found")
}

func (c *orderedItemStore) Save(object data.Object, _ string) error {

	item, ok := object.(*model.CollectionItem)

	if !ok {
		return derp.Internal("test", "unexpected object type")
	}

	saved := *item
	saved.CreateDate = 1

	for index, existing := range c.records {
		if existing.CollectionItemID == saved.CollectionItemID {
			c.records[index] = &saved
			return nil
		}
	}

	c.records = append(c.records, &saved)
	return nil
}

func (c *orderedItemStore) Delete(data.Object, string) error { return nil }

func (c *orderedItemStore) HardDelete(criteria exp.Expression) error {
	c.records = slices.DeleteFunc(c.records, func(record *model.CollectionItem) bool {
		return matchContextItem(criteria, record)
	})
	return nil
}

func (c *orderedItemStore) matching(criteria exp.Expression) []*model.CollectionItem {
	result := make([]*model.CollectionItem, 0)
	for _, record := range c.records {
		if matchContextItem(criteria, record) {
			result = append(result, record)
		}
	}
	return result
}

// uris returns the URIs of the items in one collection, in storage order
func (c *orderedItemStore) uris(collectionID primitive.ObjectID) []string {
	result := make([]string, 0)
	for _, record := range c.records {
		if record.CollectionID == collectionID {
			result = append(result, record.URI)
		}
	}
	return result
}

// matchContextItem matches every field and operator the CollectionItem service builds
func matchContextItem(criteria exp.Expression, record *model.CollectionItem) bool {
	return criteria.Match(func(predicate exp.Predicate) bool {
		switch predicate.Field {
		case "_id":
			value := predicate.Value.(primitive.ObjectID)
			switch predicate.Operator {
			case exp.OperatorEqual:
				return record.CollectionItemID == value
			case exp.OperatorGreaterThan:
				return compareObjectIDs(record.CollectionItemID, value) > 0
			case exp.OperatorLessThan:
				return compareObjectIDs(record.CollectionItemID, value) < 0
			}
			return false
		case "collectionId":
			return predicate.Value == record.CollectionID
		case "parentId":
			return predicate.Value == record.ParentID
		case "userId":
			return predicate.Value == record.UserID
		case "uri":
			return predicate.Value == record.URI
		case "collectionType":
			return predicate.Value == record.CollectionType
		case "deleteDate":
			return int64(predicate.Value.(int)) == record.DeleteDate
		}
		return false
	})
}

// compareObjectIDs orders ObjectIDs the way MongoDB does: bytewise
func compareObjectIDs(a primitive.ObjectID, b primitive.ObjectID) int {
	for index := range a {
		if a[index] != b[index] {
			return int(a[index]) - int(b[index])
		}
	}
	return 0
}

// sliceIterator is a data.Iterator over a slice of CollectionItems
type sliceIterator struct {
	records []*model.CollectionItem
	index   int
}

func (it *sliceIterator) Next(target any) bool {
	if it.index >= len(it.records) {
		return false
	}
	*(target.(*model.CollectionItem)) = *it.records[it.index]
	it.index++
	return true
}

func (it *sliceIterator) Error() error { return nil }
func (it *sliceIterator) Count() int   { return len(it.records) }
func (it *sliceIterator) Close() error { return nil }

// contextSession hands out the two fake stores by collection name
type contextSession struct {
	collections *contextCollectionStore
	items       *orderedItemStore
}

func (s contextSession) Collection(name string) data.Collection {
	if name == "Collection" {
		return s.collections
	}
	return s.items
}

func (s contextSession) Context() context.Context { return context.Background() }
func (s contextSession) Close()                   {}

// newContextTestServices wires Collection and CollectionItem services onto the fakes
func newContextTestServices() (*Collection, *CollectionItem, contextSession) {

	itemService := NewCollectionItem()
	locator := NewLocator()
	locator.host = contextTestHost

	collectionService := NewCollection()
	collectionService.collectionItemService = &itemService
	collectionService.locatorService = &locator
	collectionService.host = contextTestHost

	session := contextSession{
		collections: &contextCollectionStore{},
		items:       &orderedItemStore{},
	}

	return &collectionService, &itemService, session
}

// newTestContext stores a context Collection started by a new root Stream, and returns it
func newTestContext(t *testing.T, service *Collection, session contextSession) (model.Collection, primitive.ObjectID) {

	t.Helper()

	rootID := primitive.NewObjectID()

	record := model.NewCollection()
	record.UserID = primitive.NewObjectID()
	record.ParentID = rootID
	record.ParentType = model.CollectionParentTypeStream
	record.CollectionType = model.CollectionTypeContext
	record.Read = sliceof.String{vocab.NamespacePublic}
	record.Write = sliceof.String{vocab.NamespacePublic}

	require.NoError(t, service.Save(session, &record, "test"))

	return record, rootID
}

/******************************************
 * Serving order
 ******************************************/

// serveCollection serves one request for the collection at the given URL through hannibal's
// collection.Serve, exactly as the handlers do, and decodes the JSON
func serveCollection(t *testing.T, requestURL string, record *model.Collection, itemService *CollectionItem, session data.Session) map[string]any {

	t.Helper()

	parsed, err := url.Parse(requestURL)
	require.NoError(t, err)

	request := httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(request, recorder)

	collectionURL := contextTestHost + "/@" + record.UserID.Hex() + "/pub/collections/" + record.CollectionID.Hex()

	require.NoError(t, collection.Serve(ctx,
		collectionURL,
		itemService.CollectionCount(session, record.ParentID, record.CollectionID, exp.All()),
		itemService.CollectionIteratorFor(session, record, exp.All()),
	))

	result := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	return result
}

// readWholeCollection follows a collection from its first page to its last, as a remote
// consumer does, and returns every item id in the order it was served
func readWholeCollection(t *testing.T, record *model.Collection, itemService *CollectionItem, session data.Session) ([]string, map[string]any) {

	t.Helper()

	collectionURL := contextTestHost + "/@" + record.UserID.Hex() + "/pub/collections/" + record.CollectionID.Hex()
	header := serveCollection(t, collectionURL, record, itemService, session)

	require.Equal(t, collectionURL, header["id"], "the collection carries its own id")

	result := make([]string, 0)
	appendItems := func(page map[string]any) {
		if items, ok := page["orderedItems"].([]any); ok {
			for _, item := range items {
				result = append(result, item.(string))
			}
		}
	}

	// A small collection is served inline
	appendItems(header)

	next, _ := header["first"].(string)

	for pages := 0; next != ""; pages++ {

		require.Less(t, pages, 100, "paging must end")

		page := serveCollection(t, next, record, itemService, session)
		require.Equal(t, next, page["id"], "every page carries its own id")
		require.Equal(t, collectionURL, page["partOf"])

		appendItems(page)
		next, _ = page["next"].(string)
	}

	return result, header
}

// A context is served oldest first, across pages, so the top-level post comes first and every
// reply follows the post it answers (FEP-f228; NodeBB drops a reply whose parent it has not read)
func TestContext_ServedOldestFirstAcrossPages(t *testing.T) {

	service, itemService, session := newContextTestServices()
	record, _ := newTestContext(t, service, session)

	// A thread of 150 posts, each answering one posted earlier, so it spans three pages
	const total = 150
	inReplyTo := map[string]string{}
	written := make([]string, 0, total)

	for index := range total {

		uri := "https://remote.example/notes/" + strconv.Itoa(index)
		parent := ""

		if index > 0 {
			parent = written[(index-1)/2] // a branching tree, not a chain
		}

		inReplyTo[uri] = parent
		written = append(written, uri)
		require.NoError(t, service.AddItem(session, &record, uri, parent))
	}

	served, header := readWholeCollection(t, &record, itemService, session)

	require.Equal(t, float64(total), header["totalItems"])
	require.Equal(t, written, served, "every item, once, in the order the thread was written")
	require.Equal(t, written[0], served[0], "the top-level post is the first item")

	// NodeBB's rule: every inReplyTo precedes its child
	seen := map[string]bool{}
	for _, uri := range served {
		if parent := inReplyTo[uri]; parent != "" {
			require.True(t, seen[parent], "%s was served before its parent %s", uri, parent)
		}
		seen[uri] = true
	}
}

// A small context is served inline, still oldest first
func TestContext_ServedOldestFirstInline(t *testing.T) {

	service, itemService, session := newContextTestServices()
	record, _ := newTestContext(t, service, session)

	for _, uri := range []string{"https://a.example/root", "https://b.example/reply", "https://c.example/reply-to-reply"} {
		require.NoError(t, service.AddItem(session, &record, uri, ""))
	}

	served, header := readWholeCollection(t, &record, itemService, session)

	require.Nil(t, header["first"], "a short collection needs no pages")
	require.Equal(t, []string{"https://a.example/root", "https://b.example/reply", "https://c.example/reply-to-reply"}, served)
}

// Every other collection keeps ActivityPub's reverse-chronological order
func TestContext_OtherCollectionsStayNewestFirst(t *testing.T) {

	service, itemService, session := newContextTestServices()
	record, _ := newTestContext(t, service, session)
	record.CollectionType = model.CollectionTypeReplies
	require.NoError(t, service.Save(session, &record, "test"))

	written := make([]string, 0)
	for index := range 70 {
		uri := "https://remote.example/replies/" + strconv.Itoa(index)
		written = append(written, uri)
		require.NoError(t, service.AddItem(session, &record, uri, ""))
	}

	served, _ := readWholeCollection(t, &record, itemService, session)

	slices.Reverse(written)
	require.Equal(t, written, served)
}

// The iterator is called once per page, and one page's cursor must never leak into the next call
func TestContext_IteratorDoesNotCarryItsCursor(t *testing.T) {

	service, itemService, session := newContextTestServices()
	record, _ := newTestContext(t, service, session)

	for _, uri := range []string{"https://x.example/1", "https://x.example/2", "https://x.example/3"} {
		require.NoError(t, service.AddItem(session, &record, uri, ""))
	}

	iterator := itemService.CollectionIteratorFor(session, &record, exp.All())

	collect := func(after string) []string {
		values, err := iterator(after)
		require.NoError(t, err)
		result := make([]string, 0)
		for value := range values {
			result = append(result, value.GetString("id"))
		}
		return result
	}

	require.Equal(t, []string{"https://x.example/3"}, collect("https://x.example/2"))
	require.Equal(t, []string{"https://x.example/1", "https://x.example/2", "https://x.example/3"}, collect(""), "a later first page sees every item again")
}

/******************************************
 * Ownership on delete
 ******************************************/

// Deleting a reply removes only that reply's item, and leaves the thread's context intact
func TestContext_DeletingAReplyKeepsTheThread(t *testing.T) {

	service, _, session := newContextTestServices()
	record, _ := newTestContext(t, service, session)
	contextURL := service.ActivityPubURL(record.UserID, record.CollectionID)

	require.NoError(t, service.AddItem(session, &record, "https://local.example/root", ""))
	require.NoError(t, service.AddItem(session, &record, "https://local.example/reply", "https://local.example/root"))
	require.NoError(t, service.AddItem(session, &record, "https://remote.example/other", "https://local.example/root"))

	// The reply is a different Stream, which only inherited the context URL
	replyID := primitive.NewObjectID()
	require.NoError(t, service.RemoveFromContext(session, contextURL, replyID, "https://local.example/reply"))

	require.Len(t, session.collections.records, 1, "the context survives")
	require.Equal(t, []string{"https://local.example/root", "https://remote.example/other"}, session.items.uris(record.CollectionID))
}

// Deleting the Stream that started the conversation deletes its context and every item in it
func TestContext_DeletingTheRootDeletesTheContext(t *testing.T) {

	service, _, session := newContextTestServices()
	record, rootID := newTestContext(t, service, session)
	contextURL := service.ActivityPubURL(record.UserID, record.CollectionID)

	require.NoError(t, service.AddItem(session, &record, "https://local.example/root", ""))
	require.NoError(t, service.AddItem(session, &record, "https://remote.example/reply", "https://local.example/root"))

	require.NoError(t, service.RemoveFromContext(session, contextURL, rootID, "https://local.example/root"))

	require.Empty(t, session.collections.records, "the owner takes its context with it")
	require.Empty(t, session.items.uris(record.CollectionID))
}

// A context on another server, or one already gone, is left alone without an error
func TestContext_RemoveFromContext_RemoteOrMissing(t *testing.T) {

	service, _, session := newContextTestServices()

	require.NoError(t, service.RemoveFromContext(session, "", primitive.NewObjectID(), "https://local.example/x"))
	require.NoError(t, service.RemoveFromContext(session, "https://remote.example/contexts/1", primitive.NewObjectID(), "https://local.example/x"))

	missing := service.ActivityPubURL(primitive.NewObjectID(), primitive.NewObjectID())
	require.NoError(t, service.RemoveFromContext(session, missing, primitive.NewObjectID(), "https://local.example/x"))
}

// IsContextOwnedBy names only the Stream that started the context
func TestCollection_IsContextOwnedBy(t *testing.T) {

	streamID := primitive.NewObjectID()

	record := model.NewCollection()
	record.ParentID = streamID
	record.ParentType = model.CollectionParentTypeStream
	record.CollectionType = model.CollectionTypeContext

	require.True(t, record.IsContextOwnedBy(streamID))
	require.False(t, record.IsContextOwnedBy(primitive.NewObjectID()), "a reply never owns its thread")
	require.False(t, record.IsContextOwnedBy(primitive.NilObjectID))

	record.CollectionType = model.CollectionTypeReplies
	require.False(t, record.IsContextOwnedBy(streamID), "only a context is owned this way")
}

/******************************************
 * Remote deletes and local replies
 ******************************************/

// A post its own server deleted leaves every context, and nothing else: its Replies entry and
// the replies to it stay
func TestContext_RemoveFromAllContexts(t *testing.T) {

	service, _, session := newContextTestServices()
	first, _ := newTestContext(t, service, session)
	second, _ := newTestContext(t, service, session)

	replies, _ := newTestContext(t, service, session)
	replies.CollectionType = model.CollectionTypeReplies
	require.NoError(t, service.Save(session, &replies, "test"))

	deleted := "https://remote.example/notes/deleted"

	require.NoError(t, service.AddItem(session, &first, "https://local.example/root", ""))
	require.NoError(t, service.AddItem(session, &first, deleted, "https://local.example/root"))
	require.NoError(t, service.AddItem(session, &first, "https://remote.example/notes/child", deleted))
	require.NoError(t, service.AddItem(session, &second, deleted, ""))
	require.NoError(t, service.AddItem(session, &replies, deleted, ""))

	require.NoError(t, service.RemoveFromAllContexts(session, deleted))

	require.Equal(t, []string{"https://local.example/root", "https://remote.example/notes/child"}, session.items.uris(first.CollectionID), "sub-replies stay")
	require.Empty(t, session.items.uris(second.CollectionID))
	require.Equal(t, []string{deleted}, session.items.uris(replies.CollectionID), "only contexts are touched")

	require.NoError(t, service.RemoveFromAllContexts(session, ""), "an empty id removes nothing")
}

/******************************************
 * Membership (FEP-7888: the owner curates the context)
 ******************************************/

// admissionFixture is a local context, the Stream that started it, and the owner's answers
type admissionFixture struct {
	service    *Collection
	session    contextSession
	record     model.Collection
	root       model.Stream
	contextURL string
	closed     map[string]bool   // Local parents that refuse replies, by URL
	blocked    map[string]bool   // Actors the owner's rules filter
	cached     map[string]string // The "context" each cached document names, by URL
}

const (
	admissionRootURL  = "https://local.example/root"
	admissionReplyURL = "https://remote.example/notes/1"
	admissionAlice    = "https://remote.example/users/alice"
	admissionMallory  = "https://evil.example/users/mallory"
)

func newAdmissionFixture(t *testing.T) *admissionFixture {

	t.Helper()

	service, _, session := newContextTestServices()
	record, rootID := newTestContext(t, service, session)

	root := model.NewStream()
	root.StreamID = rootID
	root.URL = admissionRootURL
	root.DefaultAllow = model.Permissions{model.MagicGroupIDAnonymous}

	// The top-level post is the context's first item, as CalcContext writes it
	require.NoError(t, service.AddItem(session, &record, admissionRootURL, ""))

	return &admissionFixture{
		service:    service,
		session:    session,
		record:     record,
		root:       root,
		contextURL: service.ActivityPubURL(record.UserID, record.CollectionID),
		closed:     map[string]bool{},
		blocked:    map[string]bool{},
		cached:     map[string]string{},
	}
}

// owner answers as the Stream service would, from the fixture
func (fixture *admissionFixture) owner() contextOwner {
	return contextOwner{
		loadRoot: func(_ data.Session, streamID primitive.ObjectID, root *model.Stream) error {
			if streamID != fixture.root.StreamID {
				return derp.NotFound("test", "no such Stream")
			}
			*root = fixture.root
			return nil
		},
		refusesReply: func(_ data.Session, inReplyTo string) (bool, error) {
			return fixture.closed[inReplyTo], nil
		},
		senderFiltered: func(_ data.Session, ownerID primitive.ObjectID, actorID string) (bool, error) {
			if ownerID != fixture.record.UserID {
				return false, derp.Internal("test", "rules read for the wrong owner")
			}
			return fixture.blocked[actorID], nil
		},
		cachedContext: func(_ data.Session, documentURL string) (string, bool) {
			context, isCached := fixture.cached[documentURL]
			return context, isCached
		},
	}
}

// admit offers an item through the inbox path (a loaded Collection)
func (fixture *admissionFixture) admit(t *testing.T, itemURI string, inReplyTo string, actorID string) ContextAdmission {
	t.Helper()
	admitted, err := fixture.service.AdmitToContext(fixture.session, &fixture.record, itemURI, inReplyTo, actorID, fixture.owner())
	require.NoError(t, err)
	return admitted
}

// admitURL offers an item through the local path (CalcContext names the context by URL)
func (fixture *admissionFixture) admitURL(t *testing.T, itemURI string, inReplyTo string, actorID string) ContextAdmission {
	t.Helper()
	admitted, err := fixture.service.AdmitToContextURL(fixture.session, fixture.contextURL, itemURI, inReplyTo, actorID, fixture.owner())
	require.NoError(t, err)
	return admitted
}

func (fixture *admissionFixture) listed(t *testing.T, itemURI string) bool {
	t.Helper()
	found, err := fixture.service.HasItem(fixture.session, &fixture.record, itemURI)
	require.NoError(t, err)
	return found
}

// A reply to the top-level post joins, and so does a reply to that reply; each is listed once
func TestContext_Admit_ReplyToAnItemInTheContext(t *testing.T) {

	fixture := newAdmissionFixture(t)

	require.Equal(t, ContextAdmitted, fixture.admit(t, admissionReplyURL, admissionRootURL, admissionAlice))
	require.Equal(t, ContextAdmitted, fixture.admit(t, admissionReplyURL, admissionRootURL, admissionAlice), "a redelivery is idempotent")
	require.Equal(t, ContextAdmitted, fixture.admit(t, "https://other.example/notes/2", admissionReplyURL, "https://other.example/users/bob"), "a reply to a reply in the thread")

	// The local path, for a local reply
	require.Equal(t, ContextAdmitted, fixture.admitURL(t, "https://local.example/reply", "https://other.example/notes/2", "https://local.example/@carol"))

	require.Equal(t, []string{admissionRootURL, admissionReplyURL, "https://other.example/notes/2", "https://local.example/reply"}, fixture.session.items.uris(fixture.record.CollectionID))

	existing := model.NewCollectionItem()
	require.NoError(t, fixture.service.collectionItemService.LoadByURI(fixture.session, fixture.record.CollectionID, "https://local.example/reply", &existing))
	require.Equal(t, fixture.record.ParentID, existing.ParentID, "the item carries the context's parent, which the served query keys on")
}

// An unrelated actor who names this context on a post of their own is not added: naming a
// context is a claim, and only a reply to something already in the thread joins it
func TestContext_Admit_UnrelatedClaimIsRefused(t *testing.T) {

	fixture := newAdmissionFixture(t)

	// A top-level post that merely names the context
	require.Equal(t, ContextRefused, fixture.admit(t, "https://evil.example/notes/spam", "", admissionMallory))

	// A reply to a post whose own server places it in another thread
	fixture.cached["https://evil.example/notes/0"] = "https://evil.example/contexts/0"
	fixture.cached["https://elsewhere.example/notes/9"] = "https://elsewhere.example/contexts/9"
	require.Equal(t, ContextRefused, fixture.admit(t, "https://evil.example/notes/spam", "https://evil.example/notes/0", admissionMallory))
	require.Equal(t, ContextRefused, fixture.admitURL(t, "https://local.example/reply", "https://elsewhere.example/notes/9", "https://local.example/@carol"))

	// An item that names itself as its own parent
	require.Equal(t, ContextRefused, fixture.admit(t, admissionRootURL, admissionRootURL, admissionMallory))

	// No sender at all
	require.Equal(t, ContextRefused, fixture.admit(t, admissionReplyURL, admissionRootURL, ""))

	require.False(t, fixture.listed(t, "https://evil.example/notes/spam"))
	require.Equal(t, []string{admissionRootURL}, fixture.session.items.uris(fixture.record.CollectionID))
}

// A reply whose parent has not joined the context yet is pending, never refused, unless the parent
// is known to belong to another conversation; it is admitted once the parent arrives
func TestContext_Admit_OutOfOrderReplyIsPending(t *testing.T) {

	fixture := newAdmissionFixture(t)
	const child = "https://other.example/notes/2"

	// Not cached at all, cached with no context, and cached naming this very context: all pending
	require.Equal(t, ContextParentPending, fixture.admit(t, child, admissionReplyURL, "https://other.example/users/bob"))

	fixture.cached[admissionReplyURL] = ""
	require.Equal(t, ContextParentPending, fixture.admit(t, child, admissionReplyURL, "https://other.example/users/bob"))

	fixture.cached[admissionReplyURL] = fixture.contextURL
	require.Equal(t, ContextParentPending, fixture.admit(t, child, admissionReplyURL, "https://other.example/users/bob"))
	require.False(t, fixture.listed(t, child), "nothing is added while the parent is missing")

	// The parent arrives, and the retry admits the reply
	require.Equal(t, ContextAdmitted, fixture.admit(t, admissionReplyURL, admissionRootURL, admissionAlice))
	require.Equal(t, ContextAdmitted, fixture.admit(t, child, admissionReplyURL, "https://other.example/users/bob"))
	require.True(t, fixture.listed(t, child))

	// Pending is only ever the LAST answer: a blocked sender or a closed thread is refused at once
	fixture.blocked[admissionMallory] = true
	require.Equal(t, ContextRefused, fixture.admit(t, "https://evil.example/notes/1", "https://elsewhere.example/notes/unknown", admissionMallory))

	fixture.root.ReplyPolicy = model.ReplyPolicyNobody
	require.Equal(t, ContextRefused, fixture.admit(t, "https://other.example/notes/5", "https://elsewhere.example/notes/unknown", "https://other.example/users/bob"))
}

// A thread whose top-level post is closed to replies takes none, from a remote or a local author;
// nor does a reply to a local parent that refuses replies
func TestContext_Admit_ClosedReplyPolicyIsRefused(t *testing.T) {

	fixture := newAdmissionFixture(t)
	require.Equal(t, ContextAdmitted, fixture.admit(t, admissionReplyURL, admissionRootURL, admissionAlice))

	// A local parent inside the thread that refuses replies
	fixture.closed[admissionReplyURL] = true
	require.Equal(t, ContextRefused, fixture.admit(t, "https://other.example/notes/2", admissionReplyURL, "https://other.example/users/bob"))
	require.Equal(t, ContextRefused, fixture.admitURL(t, "https://local.example/reply-1", admissionReplyURL, "https://local.example/@carol"))

	// The whole thread closed at its top-level post
	fixture.root.ReplyPolicy = model.ReplyPolicyNobody
	require.Equal(t, ContextRefused, fixture.admit(t, "https://other.example/notes/3", admissionRootURL, "https://other.example/users/bob"), "remote")
	require.Equal(t, ContextRefused, fixture.admitURL(t, "https://local.example/reply-2", admissionRootURL, "https://local.example/@carol"), "local")

	// A top-level post that is no longer public accepts no replies either
	fixture.root.ReplyPolicy = ""
	fixture.root.DefaultAllow = model.Permissions{}
	require.Equal(t, ContextRefused, fixture.admit(t, "https://other.example/notes/4", admissionRootURL, "https://other.example/users/bob"))

	require.Equal(t, []string{admissionRootURL, admissionReplyURL}, fixture.session.items.uris(fixture.record.CollectionID))
}

// The context's owner decides who joins: an actor their rules block or mute is not added
func TestContext_Admit_BlockedActorIsRefused(t *testing.T) {

	fixture := newAdmissionFixture(t)
	fixture.blocked[admissionMallory] = true

	require.Equal(t, ContextRefused, fixture.admit(t, "https://evil.example/notes/1", admissionRootURL, admissionMallory))
	require.Equal(t, ContextAdmitted, fixture.admit(t, admissionReplyURL, admissionRootURL, admissionAlice), "others still join")
	require.False(t, fixture.listed(t, "https://evil.example/notes/1"))
}

// Only a local context started by a Stream admits anything: a remote, missing, or deleted-root
// context, or a collection of another type, takes nothing through this path
func TestContext_Admit_OnlyLocalContexts(t *testing.T) {

	fixture := newAdmissionFixture(t)

	for _, contextURL := range []string{"", "https://remote.example/contexts/1", fixture.service.ActivityPubURL(primitive.NewObjectID(), primitive.NewObjectID())} {
		admitted, err := fixture.service.AdmitToContextURL(fixture.session, contextURL, admissionReplyURL, admissionRootURL, admissionAlice, fixture.owner())
		require.NoError(t, err)
		require.Equal(t, ContextRefused, admitted, contextURL)
	}

	// The Stream that started the context is gone
	gone := fixture.record
	gone.ParentID = primitive.NewObjectID()
	admitted, err := fixture.service.AdmitToContext(fixture.session, &gone, admissionReplyURL, admissionRootURL, admissionAlice, fixture.owner())
	require.NoError(t, err)
	require.Equal(t, ContextRefused, admitted)

	// A collection of another type
	replies, _ := newTestContext(t, fixture.service, fixture.session)
	replies.CollectionType = model.CollectionTypeReplies
	admitted, err = fixture.service.AdmitToContext(fixture.session, &replies, admissionReplyURL, admissionRootURL, admissionAlice, fixture.owner())
	require.NoError(t, err)
	require.Equal(t, ContextRefused, admitted)
	require.Empty(t, fixture.session.items.uris(replies.CollectionID))
}

/******************************************
 * totalItems
 ******************************************/

// Adding and removing items never rewrites the Collection document, so a concurrent change to
// the Collection on another server is never overwritten by a stale copy
func TestContext_ItemsNeverSaveTheCollection(t *testing.T) {

	store := &itemStore{}
	service, session := newCollectionServiceWith(store)

	record := model.NewCollection()
	record.ParentID = primitive.NewObjectID()
	record.CollectionType = model.CollectionTypeContext

	require.NoError(t, service.AddItem(session, &record, "https://example.test/a", ""))
	require.NoError(t, service.AddItem(session, &record, "https://example.test/b", ""))
	require.NoError(t, service.RemoveItem(session, &record, "https://example.test/a"))

	require.Zero(t, store.collectionSaves)

	count, err := service.CountItems(session, &record)
	require.NoError(t, err)
	require.Equal(t, int64(1), count, "totalItems is counted on read")
}

/******************************************
 * Replica set (skips without MongoDB)
 ******************************************/

// newReplicaSetContextServices wires the services onto a real MongoDB session
func newReplicaSetContextServices() (*Collection, *CollectionItem) {

	itemService := NewCollectionItem()
	locator := NewLocator()
	locator.host = contextTestHost

	collectionService := NewCollection()
	collectionService.collectionItemService = &itemService
	collectionService.locatorService = &locator
	collectionService.host = contextTestHost

	return &collectionService, &itemService
}

// Against a real MongoDB, a context pages oldest first and its cursor moves forward
func TestContext_ReplicaSet_OldestFirst(t *testing.T) {

	_, session := newReplicaSetSession(t)
	service, itemService := newReplicaSetContextServices()

	record := model.NewCollection()
	record.UserID = primitive.NewObjectID()
	record.ParentID = primitive.NewObjectID()
	record.ParentType = model.CollectionParentTypeStream
	record.CollectionType = model.CollectionTypeContext
	require.NoError(t, service.Save(session, &record, "test"))

	written := make([]string, 0)
	for index := range 130 {
		uri := "https://remote.example/notes/" + strconv.Itoa(index)
		written = append(written, uri)
		require.NoError(t, service.AddItem(session, &record, uri, ""))
	}

	served, header := readWholeCollection(t, &record, itemService, session)

	require.Equal(t, float64(130), header["totalItems"])
	require.Equal(t, written, served)
}

// Two servers adding to one context at once, while a third edits the Collection, share nothing
// but the database: every item is counted, and the edit to the Collection survives
func TestContext_ReplicaSet_TwoWritersShareOnlyTheDatabase(t *testing.T) {

	server, session := newReplicaSetSession(t)
	setup, _ := newReplicaSetContextServices()

	record := model.NewCollection()
	record.UserID = primitive.NewObjectID()
	record.ParentID = primitive.NewObjectID()
	record.ParentType = model.CollectionParentTypeStream
	record.CollectionType = model.CollectionTypeContext
	record.Read = sliceof.String{"https://before.example/actor"}
	require.NoError(t, setup.Save(session, &record, "test"))

	const perWriter = 40
	var wait sync.WaitGroup

	for writer := range 2 {

		wait.Add(1)

		go func() {
			defer wait.Done()

			// Each writer is its own "server": its own services, its own session, and its own
			// (soon stale) copy of the Collection
			service, _ := newReplicaSetContextServices()
			writerSession, err := server.Session(t.Context())
			require.NoError(t, err)
			defer writerSession.Close()

			copyOfRecord := record

			for index := range perWriter {
				uri := "https://remote.example/" + strconv.Itoa(writer) + "/" + strconv.Itoa(index)
				require.NoError(t, service.AddItem(writerSession, &copyOfRecord, uri, ""))
			}
		}()
	}

	// Meanwhile, the Collection itself changes
	edited := record
	edited.Read = sliceof.String{"https://after.example/actor"}
	require.NoError(t, setup.Save(session, &edited, "concurrent edit"))

	wait.Wait()

	count, err := setup.CountItems(session, &record)
	require.NoError(t, err)
	require.Equal(t, int64(2*perWriter), count)

	stored := model.NewCollection()
	require.NoError(t, setup.LoadByID(session, record.UserID, record.CollectionID, &stored))
	require.Equal(t, sliceof.String{"https://after.example/actor"}, stored.Read, "no add rewrote the Collection from a stale copy")
}
