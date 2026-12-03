package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskSearchAuthorConsent brings the search index in line with one User's search consent (args: userId).
// User.Save queues it when `isIndexable` turns off; it reads the setting when it runs.
const TaskSearchAuthorConsent = "SearchResult-AuthorConsent"

// searchConsentBatchSize is how many URLs one delete names when clearing a User's older rows
const searchConsentBatchSize = 100

// searchConsentRecheckDelay is how long after the first cleanup the second one runs
const searchConsentRecheckDelay = 10 * 60

// PublishAuthorConsent queues TaskSearchAuthorConsent for one User, once the caller's transaction commits.
// It is signed per User, so a burst of saves queues one task, and the task reads the User's current
// setting when it runs, so a stale one converges.
//
// RULE: It queues the cleanup twice: now, and again searchConsentRecheckDelay later.  A Stream save
// on another server that read the author's consent just before it turned off can write its row back
// after the first cleanup; the second removes it.  The read-time checks (FilterConsenting,
// AuthorConsents) keep such a row from being shown or sent in between, so this only shortens how
// long it is stored.
func (service *SearchResult) PublishAuthorConsent(session data.Session, userID primitive.ObjectID) {

	signature := TaskSearchAuthorConsent + ":" + service.hostname + ":" + userID.Hex()

	arguments := mapof.Any{
		"hostname": service.hostname,
		"userId":   userID.Hex(),
	}

	postcommit.Publish(session, service.queue, TaskSearchAuthorConsent, arguments,
		queue.WithSignature(signature),
	)

	postcommit.Publish(session, service.queue, TaskSearchAuthorConsent, arguments,
		queue.WithSignature(signature+":recheck"),
		queue.WithDelaySeconds(searchConsentRecheckDelay),
	)
}

// FilterConsenting returns the provided rows without those whose author does not consent to search
// now (FEP-5feb).  It reads every author on the page in one query (User.ConsentingToSearch), so a
// search page or an outbox page costs at most two more queries, whatever its length.  A row is checked by its
// `authorId`, which is set exactly when a User's consent governs it; a row without one (a website
// page, a remote row, or a row indexed before 2026-12-03, which upgrade slot 41 and the cleanup task
// already cleared for authors who do not consent) is kept.  It then drops the rows of consenting
// authors' posts whose own search scope is narrower than public (FEP-268d), in one more query.  It
// never changes the order of the rows, and returns a new slice.
func (service *SearchResult) FilterConsenting(session data.Session, rows []model.SearchResult) ([]model.SearchResult, error) {

	authorIDs := make([]primitive.ObjectID, 0, len(rows))

	for index := range rows {
		if !rows[index].AuthorID.IsZero() {
			authorIDs = append(authorIDs, rows[index].AuthorID)
		}
	}

	consenting := map[primitive.ObjectID]bool{}

	if len(authorIDs) > 0 {

		var err error
		consenting, err = service.userService.ConsentingToSearch(session, authorIDs)

		if err != nil {
			return nil, derp.Wrap(err, "service.SearchResult.FilterConsenting", "Reading authors' search consent", len(authorIDs))
		}
	}

	rows = keepConsentingRows(rows, consenting)

	// RULE: A post whose own search scope (FEP-268d) is narrower than public leaves search, whatever its
	// author's default.  The Stream is the arbiter, so this is read now, not copied onto the row.
	urls := make([]string, 0, len(rows))

	for index := range rows {
		if !rows[index].AuthorID.IsZero() && (rows[index].URL != "") {
			urls = append(urls, rows[index].URL)
		}
	}

	narrowed, err := service.narrowedStreamURLs(session, consenting, urls)

	if err != nil {
		return nil, derp.Wrap(err, "service.SearchResult.FilterConsenting", "Reading search scopes", len(consenting))
	}

	return dropNarrowedRows(rows, narrowed), nil
}

// narrowedStreamURLs returns which of the provided URLs are the provided authors' own posts whose search
// scope is narrower than public (FEP-268d).  It is one query, served by the partial idx_Stream_AttributedTo
// (which is why it names `deleteDate: 0`), and it reads only the posts on the page, so an author who
// narrowed a whole Artifact of thousands of posts costs no more than one who narrowed none.  A website page is not
// held to its author's settings (model.StreamIsOutboxContent), so its URL is never returned.
func (service *SearchResult) narrowedStreamURLs(session data.Session, authors map[primitive.ObjectID]bool, urls []string) (map[string]bool, error) {

	result := make(map[string]bool)

	authorIDs := make([]primitive.ObjectID, 0, len(authors))

	for authorID, consents := range authors {
		if consents {
			authorIDs = append(authorIDs, authorID)
		}
	}

	if (len(authorIDs) == 0) || (len(urls) == 0) {
		return result, nil
	}

	criteria := exp.In("attributedTo.userId", authorIDs).
		AndEqual("deleteDate", 0).
		AndIn("searchScope", model.SearchScopesNarrowerThanPublic()).
		AndIn("url", urls)

	fields := append(model.StreamOutboxContentFields(), "searchScope")
	streams, err := service.streamService.Range(session, criteria, option.Fields(fields...))

	if err != nil {
		return nil, derp.Wrap(err, "service.SearchResult.narrowedStreamURLs", "Listing narrowed Streams", len(authorIDs))
	}

	for stream := range streams {
		if (stream.URL != "") && model.StreamIsOutboxContent(&stream) && !model.StreamSearchScopeAllowsPublic(&stream) {
			result[stream.URL] = true
		}
	}

	return result, nil
}

// dropNarrowedRows returns, in order, the rows whose URL is not in the narrowed set
func dropNarrowedRows(rows []model.SearchResult, narrowed map[string]bool) []model.SearchResult {

	if len(narrowed) == 0 {
		return rows
	}

	result := make([]model.SearchResult, 0, len(rows))

	for index := range rows {
		if !narrowed[rows[index].URL] {
			result = append(result, rows[index])
		}
	}

	return result
}

// keepConsentingRows returns, in order, the rows that name no author or whose author is in the
// consenting set
func keepConsentingRows(rows []model.SearchResult, consenting map[primitive.ObjectID]bool) []model.SearchResult {

	result := make([]model.SearchResult, 0, len(rows))

	for index := range rows {
		if authorID := rows[index].AuthorID; authorID.IsZero() || consenting[authorID] {
			result = append(result, rows[index])
		}
	}

	return result
}

// SyncAuthorConsent removes every row of a User who does not consent to search now (FEP-5feb: a post
// "MUST be removed from search" when `indexable` turns false): rows naming them as their author, their
// own profile row, and rows indexed before AuthorID existed, found through the URLs of their Streams.
// A User who does consent keeps their rows, and each Stream is indexed again on its next save; nothing
// is re-indexed here.  It is idempotent, so a repeated or stale run changes nothing more.
func (service *SearchResult) SyncAuthorConsent(session data.Session, userID primitive.ObjectID) error {

	const location = "service.SearchResult.SyncAuthorConsent"

	// Read the User's setting as it is now.  A User who no longer exists consents to nothing.
	user := model.NewUser()

	if err := service.userService.LoadByID(session, userID, &user); err != nil {

		if !derp.IsNotFound(err) {
			return derp.Wrap(err, location, "Loading User", userID)
		}

	} else if model.UserConsentsToSearch(&user) {
		return nil
	}

	// Remove every row that names this author
	if err := service.collection(session).HardDelete(exp.Equal("authorId", userID)); err != nil {
		return derp.Wrap(err, location, "Removing the User's search results", userID)
	}

	// Remove their profile row, which rows indexed before AuthorID existed do not name
	if user.ProfileURL != "" {
		if err := service.collection(session).HardDelete(exp.Equal("url", user.ProfileURL)); err != nil {
			return derp.Wrap(err, location, "Removing the User's profile from search", userID)
		}
	}

	// Remove older rows by the URLs of the User's own posts.  A website page they wrote is not held to
	// their consent (model.StreamIsOutboxContent), so its row stays.
	streams, err := service.streamService.Range(session, exp.Equal("attributedTo.userId", userID), option.Fields(model.StreamOutboxContentFields()...))

	if err != nil {
		return derp.Wrap(err, location, "Listing the User's Streams", userID)
	}

	urls := make([]string, 0, searchConsentBatchSize)

	for stream := range streams {

		if (stream.URL == "") || !model.StreamIsOutboxContent(&stream) {
			continue
		}

		urls = append(urls, stream.URL)

		if len(urls) == searchConsentBatchSize {

			if err := service.deleteByURLs(session, urls); err != nil {
				return derp.Wrap(err, location, "Removing the User's older search results", userID)
			}

			urls = urls[:0]
		}
	}

	if err := service.deleteByURLs(session, urls); err != nil {
		return derp.Wrap(err, location, "Removing the User's older search results", userID)
	}

	return nil
}

// deleteByURLs hard-deletes the rows for the provided URLs, in one statement
func (service *SearchResult) deleteByURLs(session data.Session, urls []string) error {

	if len(urls) == 0 {
		return nil
	}

	return service.collection(session).HardDelete(exp.In("url", urls))
}

// AuthorConsents reports whether the local author of a SearchResult consents, now, to its being
// offered to search, and the post's own search scope (FEP-268d) does not narrow it.  Only local rows have a local author.  A row indexed before AuthorID existed
// finds its author through its Stream (or its profile), and a local row whose record is gone has
// nobody to consent for it.  This reads the User record, so it is correct on every server.
func (service *SearchResult) AuthorConsents(session data.Session, searchResult *model.SearchResult) (bool, error) {

	const location = "service.SearchResult.AuthorConsents"

	if !searchResult.Local {
		return true, nil
	}

	authorID := searchResult.AuthorID

	if authorID.IsZero() {

		found, err := service.legacyAuthorID(session, searchResult, &authorID)

		if err != nil {
			return false, derp.Wrap(err, location, "Finding the author", searchResult.URL)
		}

		if !found {
			return false, nil
		}

		// A website page is not held to anyone's consent
		if authorID.IsZero() {
			return true, nil
		}
	}

	consenting, err := service.userService.ConsentingToSearch(session, []primitive.ObjectID{authorID})

	if err != nil {
		return false, derp.Wrap(err, location, "Reading the author's consent", authorID)
	}

	if !consenting[authorID] {
		return false, nil
	}

	// RULE: A post whose own search scope is narrower than public is not offered (FEP-268d)
	narrowed, err := service.narrowedStreamURLs(session, consenting, []string{searchResult.URL})

	if err != nil {
		return false, derp.Wrap(err, location, "Reading the post's search scope", authorID)
	}

	return !narrowed[searchResult.URL], nil
}

// legacyAuthorID finds the author of a local row that does not name one.  It reports FALSE when the
// Stream or User behind the row no longer exists.
func (service *SearchResult) legacyAuthorID(session data.Session, searchResult *model.SearchResult, authorID *primitive.ObjectID) (bool, error) {

	if searchResult.Type == "Person" {

		user := model.NewUser()

		if err := service.userService.LoadByProfileURL(session, searchResult.URL, &user); err != nil {

			if derp.IsClientError(err) {
				return false, nil
			}

			return false, err
		}

		*authorID = user.UserID
		return true, nil
	}

	stream := model.NewStream()

	if err := service.streamService.LoadByURL(session, searchResult.URL, &stream); err != nil {

		if derp.IsClientError(err) {
			return false, nil
		}

		return false, err
	}

	*authorID = model.StreamSearchAuthor(&stream)
	return true, nil
}
