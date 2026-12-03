package service

import (
	"testing"
	"text/template"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/set"
	"github.com/benpate/data"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against the local replica set, because data-mock cannot match the inline journal's
// deleteDate (which every User and Stream read filters on) and does not implement HardDelete.  Each
// skips at once when no replica set is reachable (domainTestUnavailable).

const searchConsentHost = "https://example.com"

// newSearchConsentServices returns the User, Stream, and SearchResult services wired to each other,
// with one searchable Template ("searchable")
func newSearchConsentServices() (*User, *Stream, *SearchResult) {

	searchable := model.NewTemplate("searchable", nil)
	searchable.SearchOptions["name"] = template.Must(template.New("name").Parse("{{.Label}}"))

	userService := &User{host: searchConsentHost}
	templates := &Template{templates: set.Map[model.Template]{"searchable": searchable}}

	streamService := &Stream{
		userService:     userService,
		templateService: templates,
		locatorService:  &Locator{host: searchConsentHost},
		host:            searchConsentHost,
	}

	searchResultService := &SearchResult{userService: userService, streamService: streamService}

	return userService, streamService, searchResultService
}

// saveSearchConsentUser stores a User directly, without User.Save's side effects
func saveSearchConsentUser(t *testing.T, session data.Session, indexable bool) model.User {
	user := model.NewUser()
	user.EmailAddress = user.UserID.Hex() + "@example.com"
	user.IsPublic = true
	user.IsIndexable = indexable
	user.ProfileURL = searchConsentHost + "/@" + user.UserID.Hex()
	require.NoError(t, session.Collection("User").Save(&user, "test"))
	return user
}

// saveSearchConsentStream stores a published, public post in the provided User's outbox
func saveSearchConsentStream(t *testing.T, session data.Session, authorID primitive.ObjectID) model.Stream {
	return saveSearchConsentStreamAt(t, session, authorID, func(stream *model.Stream) {
		stream.NavigationID = model.StreamNavigationProfile
		stream.ParentID = authorID
	})
}

// saveSearchConsentPage stores a published, public top-level website page written by the provided User
func saveSearchConsentPage(t *testing.T, session data.Session, authorID primitive.ObjectID) model.Stream {
	return saveSearchConsentStreamAt(t, session, authorID, func(stream *model.Stream) {
		stream.NavigationID = stream.StreamID.Hex()
	})
}

// saveSearchConsentStreamAt stores a published, public Stream written by the provided User, placed by locate
func saveSearchConsentStreamAt(t *testing.T, session data.Session, authorID primitive.ObjectID, locate func(*model.Stream)) model.Stream {
	stream := model.NewStream()
	stream.TemplateID = "searchable"
	stream.Label = "A post"
	stream.URL = searchConsentHost + "/" + stream.StreamID.Hex()
	stream.PublishDate = time.Now().Add(-time.Hour).Unix()
	stream.DefaultAllow = model.Permissions{model.MagicGroupIDAnonymous}
	stream.AttributedTo.UserID = authorID
	locate(&stream)
	require.NoError(t, session.Collection("Stream").Save(&stream, "test"))
	return stream
}

// saveSearchConsentRow stores a SearchResult directly, as an older row (no AuthorID) or a new one
func saveSearchConsentRow(t *testing.T, session data.Session, url string, resultType string, authorID primitive.ObjectID) model.SearchResult {
	row := model.NewSearchResult()
	row.URL = url
	row.Type = resultType
	row.Name = "row"
	row.Local = true
	row.AuthorID = authorID
	require.NoError(t, session.Collection("SearchResult").Save(&row, "test"))
	return row
}

// searchConsentRowExists reports whether a row for the URL is still stored
func searchConsentRowExists(t *testing.T, session data.Session, url string) bool {
	count, err := session.Collection("SearchResult").Count(exp.Equal("url", url))
	require.NoError(t, err)
	return count > 0
}

// TestStream_SearchResult_RefusesNonIndexableAuthor: a public, published, searchable Stream is indexed
// only while its author consents, and otherwise yields the delete marker Sync removes rows with
func TestStream_SearchResult_RefusesNonIndexableAuthor(t *testing.T) {

	_, session := newReplicaSetSession(t)
	_, streamService, _ := newSearchConsentServices()

	consenting := saveSearchConsentUser(t, session, true)
	refusing := saveSearchConsentUser(t, session, false)

	indexed := saveSearchConsentStream(t, session, consenting.UserID)
	result := streamService.SearchResult(session, &indexed)
	require.False(t, result.IsDeleted())
	require.Equal(t, consenting.UserID, result.AuthorID, "a row names its author, so the author's rows can be found")

	refused := saveSearchConsentStream(t, session, refusing.UserID)
	result = streamService.SearchResult(session, &refused)
	require.True(t, result.IsDeleted(), "an author who turned off isIndexable is not indexed")
	require.Equal(t, refused.URL, result.URL)

	// An author who no longer exists consents to nothing
	orphaned := saveSearchConsentStream(t, session, primitive.NewObjectID())
	require.True(t, streamService.SearchResult(session, &orphaned).IsDeleted())

	// A Stream with no local author keeps the old rule
	unattributed := saveSearchConsentPage(t, session, primitive.NilObjectID)
	require.False(t, streamService.SearchResult(session, &unattributed).IsDeleted())

	// So does a website page written by an admin who never turned on isIndexable, and its row names no author
	page := saveSearchConsentPage(t, session, refusing.UserID)
	result = streamService.SearchResult(session, &page)
	require.False(t, result.IsDeleted(), "a website page is not held to its author's consent")
	require.True(t, result.AuthorID.IsZero())
}

// TestUser_ConsentingToSearch: one query reads a page of authors, leaving out those who refuse,
// are missing, or are deleted
func TestUser_ConsentingToSearch(t *testing.T) {

	_, session := newReplicaSetSession(t)
	userService, _, _ := newSearchConsentServices()

	consenting := saveSearchConsentUser(t, session, true)
	refusing := saveSearchConsentUser(t, session, false)

	deleted := saveSearchConsentUser(t, session, true)
	require.NoError(t, session.Collection("User").Delete(&deleted, "test"))

	result, err := userService.ConsentingToSearch(session, []primitive.ObjectID{
		consenting.UserID, refusing.UserID, deleted.UserID, primitive.NewObjectID(), primitive.NilObjectID, consenting.UserID,
	})

	require.NoError(t, err)
	require.Equal(t, map[primitive.ObjectID]bool{consenting.UserID: true}, result)

	stored, err := userService.storedIsIndexable(session, consenting.UserID)
	require.NoError(t, err)
	require.True(t, stored)

	stored, err = userService.storedIsIndexable(session, refusing.UserID)
	require.NoError(t, err)
	require.False(t, stored)
}

// TestSearchResult_AuthorConsents: the send-time check reads the author's record now, for new rows by
// AuthorID and for older rows through their Stream or profile
func TestSearchResult_AuthorConsents(t *testing.T) {

	_, session := newReplicaSetSession(t)
	_, _, searchResultService := newSearchConsentServices()

	consenting := saveSearchConsentUser(t, session, true)
	refusing := saveSearchConsentUser(t, session, false)

	check := func(row model.SearchResult) bool {
		consents, err := searchResultService.AuthorConsents(session, &row)
		require.NoError(t, err)
		return consents
	}

	// Rows that name their author
	require.True(t, check(saveSearchConsentRow(t, session, searchConsentHost+"/a", "Note", consenting.UserID)))
	require.False(t, check(saveSearchConsentRow(t, session, searchConsentHost+"/b", "Note", refusing.UserID)))

	// Older rows, found through their Stream
	consentingStream := saveSearchConsentStream(t, session, consenting.UserID)
	refusingStream := saveSearchConsentStream(t, session, refusing.UserID)
	require.True(t, check(saveSearchConsentRow(t, session, consentingStream.URL, "Note", primitive.NilObjectID)))
	require.False(t, check(saveSearchConsentRow(t, session, refusingStream.URL, "Note", primitive.NilObjectID)))

	// Older profile rows, found through the User
	require.True(t, check(saveSearchConsentRow(t, session, consenting.ProfileURL, "Person", primitive.NilObjectID)))
	require.False(t, check(saveSearchConsentRow(t, session, refusing.ProfileURL, "Person", primitive.NilObjectID)))

	// An older row of a website page is not held to its author's consent
	refusingPage := saveSearchConsentPage(t, session, refusing.UserID)
	require.True(t, check(saveSearchConsentRow(t, session, refusingPage.URL, "Page", primitive.NilObjectID)))

	// A local row whose Stream is gone has nobody to consent for it
	require.False(t, check(saveSearchConsentRow(t, session, searchConsentHost+"/"+primitive.NewObjectID().Hex(), "Note", primitive.NilObjectID)))

	// A remote row is not held to a local author's consent
	remote := saveSearchConsentRow(t, session, "https://remote.example/post", "Note", primitive.NilObjectID)
	remote.Local = false
	require.True(t, check(remote))
}

// TestSearchResult_SyncAuthorConsent: the cleanup task removes every row of an author who does not
// consent when it runs (new rows, their profile, and older rows found through their outbox posts),
// leaves their website pages and everyone else's rows alone, does nothing for an author who consents again, and is safe to repeat
func TestSearchResult_SyncAuthorConsent(t *testing.T) {

	_, session := newReplicaSetSession(t)
	_, _, searchResultService := newSearchConsentServices()

	author := saveSearchConsentUser(t, session, false)
	other := saveSearchConsentUser(t, session, true)

	newRow := saveSearchConsentRow(t, session, searchConsentHost+"/new", "Note", author.UserID)
	profileRow := saveSearchConsentRow(t, session, author.ProfileURL, "Person", primitive.NilObjectID)
	olderStream := saveSearchConsentStream(t, session, author.UserID)
	olderRow := saveSearchConsentRow(t, session, olderStream.URL, "Note", primitive.NilObjectID)
	othersRow := saveSearchConsentRow(t, session, searchConsentHost+"/other", "Note", other.UserID)
	page := saveSearchConsentPage(t, session, author.UserID)
	pageRow := saveSearchConsentRow(t, session, page.URL, "Page", primitive.NilObjectID)

	for run := 0; run < 2; run++ {
		require.NoError(t, searchResultService.SyncAuthorConsent(session, author.UserID))
	}

	require.False(t, searchConsentRowExists(t, session, newRow.URL))
	require.False(t, searchConsentRowExists(t, session, profileRow.URL))
	require.False(t, searchConsentRowExists(t, session, olderRow.URL))
	require.True(t, searchConsentRowExists(t, session, othersRow.URL))
	require.True(t, searchConsentRowExists(t, session, pageRow.URL), "a website page the author wrote keeps its row")

	// A stale task for an author who consents again removes nothing
	require.NoError(t, searchResultService.SyncAuthorConsent(session, other.UserID))
	require.True(t, searchConsentRowExists(t, session, othersRow.URL))
}

// TestSearchConsentChanged: only a save that turns consent off queues the cleanup
func TestSearchConsentChanged(t *testing.T) {
	require.True(t, searchConsentChanged(false, true, &model.User{IsIndexable: false}))
	require.False(t, searchConsentChanged(false, false, &model.User{IsIndexable: false}), "already off")
	require.False(t, searchConsentChanged(false, true, &model.User{IsIndexable: true}), "still on")
	require.False(t, searchConsentChanged(true, false, &model.User{IsIndexable: false}), "a new User has no rows")
}

// TestSearchResult_FilterConsenting: a page of rows loses the rows of authors who do not consent now,
// read in one query, and keeps rows that name no author
func TestSearchResult_FilterConsenting(t *testing.T) {

	_, session := newReplicaSetSession(t)
	_, _, searchResultService := newSearchConsentServices()

	consenting := saveSearchConsentUser(t, session, true)
	refusing := saveSearchConsentUser(t, session, false)

	rows := []model.SearchResult{
		saveSearchConsentRow(t, session, searchConsentHost+"/kept", "Note", consenting.UserID),
		saveSearchConsentRow(t, session, searchConsentHost+"/raced", "Note", refusing.UserID),
		saveSearchConsentRow(t, session, searchConsentHost+"/page", "Page", primitive.NilObjectID),
		saveSearchConsentRow(t, session, searchConsentHost+"/gone", "Note", primitive.NewObjectID()),
	}

	kept, err := searchResultService.FilterConsenting(session, rows)
	require.NoError(t, err)

	urls := make([]string, 0, len(kept))
	for _, row := range kept {
		urls = append(urls, row.URL)
	}

	require.Equal(t, []string{searchConsentHost + "/kept", searchConsentHost + "/page"}, urls)
}

// TestSearchResult_SearchScopeNarrows (FEP-268d): a post whose own search scope is narrower than public is
// never indexed, and a row written before the scope narrowed is hidden when it is read, by FilterConsenting
// and AuthorConsents alike.  A website page with a narrow scope is not held to it.
func TestSearchResult_SearchScopeNarrows(t *testing.T) {

	_, session := newReplicaSetSession(t)
	_, streamService, searchResultService := newSearchConsentServices()

	author := saveSearchConsentUser(t, session, true)

	narrowed := saveSearchConsentStreamAt(t, session, author.UserID, func(stream *model.Stream) {
		stream.NavigationID = model.StreamNavigationProfile
		stream.ParentID = author.UserID
		stream.SearchScope = model.SearchScopeFollowers
	})

	open := saveSearchConsentStream(t, session, author.UserID)

	page := saveSearchConsentStreamAt(t, session, author.UserID, func(stream *model.Stream) {
		stream.NavigationID = stream.StreamID.Hex()
		stream.SearchScope = model.SearchScopeNone
	})

	// Indexing
	require.True(t, streamService.SearchResult(session, &narrowed).IsDeleted(), "a narrowed post is not indexed")
	require.False(t, streamService.SearchResult(session, &open).IsDeleted())
	require.False(t, streamService.SearchResult(session, &page).IsDeleted(), "a website page is not held to a User's scope")

	// Reading: the narrowed post's row (written before it narrowed) is hidden, the others kept
	rows := []model.SearchResult{
		saveSearchConsentRow(t, session, narrowed.URL, "Note", author.UserID),
		saveSearchConsentRow(t, session, open.URL, "Note", author.UserID),
		saveSearchConsentRow(t, session, page.URL, "Page", primitive.NilObjectID),
	}

	kept, err := searchResultService.FilterConsenting(session, rows)
	require.NoError(t, err)
	require.Len(t, kept, 2)
	require.Equal(t, open.URL, kept[0].URL)
	require.Equal(t, page.URL, kept[1].URL)

	consents, err := searchResultService.AuthorConsents(session, &rows[0])
	require.NoError(t, err)
	require.False(t, consents, "a narrowed post is never syndicated to search followers")

	consents, err = searchResultService.AuthorConsents(session, &rows[1])
	require.NoError(t, err)
	require.True(t, consents)
}
