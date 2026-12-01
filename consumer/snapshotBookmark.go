package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// SnapshotBookmark copies a post a User just saved into plain text on their Bookmark, so the saved
// list still shows it after the post is deleted, its server goes offline, or its cached copy expires
// (seven days).  Bookmark.Set queues it post-commit; the Save button never waits on another server.
func SnapshotBookmark(factory *service.Factory, session data.Session, user *model.User, args mapof.Any) queue.Result {

	const location = "consumer.SnapshotBookmark"

	url := args.GetString("url")

	if url == "" {
		return queue.Failure(derp.BadRequest(location, "url is required"))
	}

	bookmarkService := factory.Bookmark()

	// Fetch through the User's own client, so their rules decide what they can see
	document, err := factory.ActivityStream().UserClient(user.UserID).Load(url)

	if err != nil {

		if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
			return queue.Requeue(delay)
		}

		// Gone for good: keep the bookmark, and say so
		if derp.IsNotFoundOrGone(err) {
			return statusResult(bookmarkService.SetStatus(session, user.UserID, url, model.BookmarkStatusGone), location, url)
		}

		// Refused, by the User's own rules or by the post's server
		if derp.IsClientError(err) {
			return statusResult(bookmarkService.SetStatus(session, user.UserID, url, model.BookmarkStatusHidden), location, url)
		}

		return queue.Error(derp.Wrap(err, location, "Loading saved post", url))
	}

	kind, snapshot := service.NewBookmarkSnapshot(document, time.Now().Unix())

	if err := bookmarkService.SaveSnapshot(session, user.UserID, url, kind, snapshot); err != nil {
		return queue.Error(derp.Wrap(err, location, "Saving snapshot", url))
	}

	return queue.Success()
}

// statusResult ends a snapshot that found the post unavailable.  The outcome is known and permanent,
// so it ends successfully with a debug line, as consumer/AGENTS.md asks.
func statusResult(err error, location string, url string) queue.Result {

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Recording unavailable post", url))
	}

	log.Debug().Str("location", location).Str("url", url).Msg("Saved post is unavailable; keeping the bookmark")
	return queue.Success()
}
