package mastodon

import (
	"strconv"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
)

// homeCollectionLabel names the saved Collection that brought a post into the home timeline
type homeCollectionLabel struct {
	ID   string `json:"id"`   // The Collection's ID (its owner's UserID)
	Name string `json:"name"` // The list's name: the owner's Recommends name, or else the owner's display name
}

// homeEntry is one entry of Emissary's labelled home timeline.  It is a Mastodon Status with one more field,
// written flat because the Status is embedded.  toot's Status has no room for an extension, which is why the
// route exists at all.
type homeEntry struct {
	object.Status
	Collection *homeCollectionLabel `json:"collection"` // The saved Collection that brought this post, or null
}

// GetEmissaryTimeline_Home answers what GET /api/v1/timelines/home answers (the same posts, order, paging
// parameters and Link header), and adds `collection: {id, name}` to each post that a Collection the token's
// User has saved brought to their feed, or `collection: null` for any other.  A client that wants the
// "via <Collection>" label calls this and falls back to the Mastodon route when it answers 404.
//
// The User is always the token's.  A Collection is named only while that User still has it saved, so an id or
// name the caller has not saved is never sent, even when the post carries it.
func GetEmissaryTimeline_Home(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetEmissaryTimeline_Home"

	return func(ctx echo.Context) error {

		setSavedCollectionsHeaders(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasHomeTimelineScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		pager := homePager(ctx)
		var newsItems []model.NewsItem
		var hasMore bool

		// segment=subscriptions keeps only what For You leaves out.  Any other value is the whole home timeline.
		if ctx.QueryParam("segment") == homeSegmentSubscriptions {
			newsItems, hasMore, err = querySubscriptionsNewsItems(factory, session, auth, pager)
		} else {
			newsItems, hasMore, err = queryHomeNewsItems(factory, session, auth, pager)
		}

		if err != nil {
			return derp.Wrap(err, location, "Retrieving newsItems", auth.UserID)
		}

		labels, err := homeCollectionLabels(factory, session, auth.UserID, newsItems)

		if err != nil {
			return derp.Wrap(err, location, "Naming Collections", auth.UserID)
		}

		statuses := newsItemsToToots(factory, session, auth, newsItems)
		result := make([]homeEntry, len(statuses))

		for index := range statuses {
			result[index] = homeEntry{Status: statuses[index], Collection: labels[index]}
		}

		setPageLinkHeader(ctx, getPageInfo(newsItems, hasMore))

		return ctx.JSON(http.StatusOK, result)
	}
}

// homeSegmentSubscriptions is the value of the home route's `segment` parameter that asks for Subscriptions only
const homeSegmentSubscriptions = "subscriptions"

// querySubscriptionsNewsItems reads one page of the User's publication posts and saved-Collection posts, with
// the same cursors, order, limit and next-page rule as the home timeline
func querySubscriptionsNewsItems(factory *service.Factory, session data.Session, auth model.Authorization, pager txn.QueryPager) ([]model.NewsItem, bool, error) {

	publicationIDs, err := publicationIDsFor(factory, session, auth.UserID)

	if err != nil {
		return nil, false, derp.Wrap(err, "handler.mastodon.querySubscriptionsNewsItems", "Finding publications", auth.UserID)
	}

	return querySegmentNewsItems(factory, session, auth, pager, service.SubscriptionsAPICriteria(publicationIDs))
}

// querySegmentNewsItems reads one page of the token User's NewsItems that match a segment's criteria.  It asks
// for one row more than the page holds, and that row alone decides whether an older page exists.
func querySegmentNewsItems(factory *service.Factory, session data.Session, auth model.Authorization, pager txn.QueryPager, segment exp.Expression) ([]model.NewsItem, bool, error) {

	criteria := queryExpressionWithCursors(pager, "rank", newsItemCursor(factory, session, auth.UserID)).And(segment)
	limit := pageLimit(pager.QueryPage().Limit)

	newsItems, err := factory.NewsFeed().QueryByUserID(session, auth.UserID, criteria, option.SortDesc("rank"), option.MaxRows(peekLimit(limit)))

	if err != nil {
		return nil, false, err
	}

	newsItems, hasMore := trimPage(newsItems, limit, model.NewsItem.GetRank)

	return newsItems, hasMore, nil
}

// homePager reads the paging parameters the home timeline takes.  An unusable limit is left at zero, which
// pageLimit turns into the default, and a cursor that is not one is ignored by cursorValue.
func homePager(ctx echo.Context) txn.GetTimeline_Home {

	limit, err := strconv.ParseInt(ctx.QueryParam("limit"), 10, 64)

	if err != nil {
		limit = 0
	}

	return txn.GetTimeline_Home{
		MaxID:   ctx.QueryParam("max_id"),
		MinID:   ctx.QueryParam("min_id"),
		SinceID: ctx.QueryParam("since_id"),
		Limit:   limit,
	}
}

// homeCollectionLabels returns, for each NewsItem, the label of the first Collection it names that the User
// still has saved, or nil.  It reads the User's saves for the page's ids in one query and the owners in one
// more, so a page costs two reads however many Collections it names.
func homeCollectionLabels(factory *service.Factory, session data.Session, userID primitive.ObjectID, newsItems []model.NewsItem) ([]*homeCollectionLabel, error) {

	const location = "handler.mastodon.homeCollectionLabels"

	labels := make([]*homeCollectionLabel, len(newsItems))

	// Collect each distinct id the page names
	seen := make(map[string]struct{})
	candidates := make([]string, 0)

	for _, newsItem := range newsItems {
		for _, collectionID := range newsItem.CollectionIDs {
			if _, found := seen[collectionID]; !found {
				seen[collectionID] = struct{}{}
				candidates = append(candidates, collectionID)
			}
		}
	}

	if len(candidates) == 0 {
		return labels, nil
	}

	// RULE: Only what this User has saved can be named.  Anything else on the post is left out.
	saved, err := factory.SavedCollection().SavedAmong(session, userID, candidates)

	if err != nil {
		return nil, derp.Wrap(err, location, "Finding saved Collections", userID)
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(saved))

	for collectionID := range saved {
		if ownerID, err := primitive.ObjectIDFromHex(collectionID); err == nil {
			ownerIDs = append(ownerIDs, ownerID)
		}
	}

	if len(ownerIDs) == 0 {
		return labels, nil
	}

	owners, err := factory.User().Query(session, exp.In("_id", ownerIDs), option.MaxRows(int64(len(ownerIDs))))

	if err != nil {
		return nil, derp.Wrap(err, location, "Loading Collection owners", userID)
	}

	names := make(map[string]string, len(owners))

	for _, owner := range owners {
		if name := collectionName(&owner); name != "" {
			names[owner.UserID.Hex()] = name
		}
	}

	for index, newsItem := range newsItems {
		for _, collectionID := range newsItem.CollectionIDs {

			// The names were read only for Collections this User saved.  An owner who is gone has no name, so the
			// post goes without a label rather than a made-up one.
			if name, found := names[collectionID]; found {
				labels[index] = &homeCollectionLabel{ID: collectionID, Name: name}
				break
			}
		}
	}

	return labels, nil
}

// collectionName is the name a reader sees for an owner's list: its Recommends name, or else the owner's name
func collectionName(owner *model.User) string {

	if name := strings.TrimSpace(owner.RecommendsName); name != "" {
		return name
	}

	return strings.TrimSpace(owner.DisplayName)
}

// setPageLinkHeader writes the Link header exactly as toot-echo does for its paged routes: absolute URLs
// built from the request, keeping the request's other parameters
func setPageLinkHeader(ctx echo.Context, pageInfo toot.PageInfo) {
	baseURL := ctx.Scheme() + "://" + ctx.Request().Host + ctx.Request().URL.RequestURI()
	pageInfo.SetHeader(ctx.Response().Header(), baseURL)
}

// hasHomeTimelineScope returns TRUE when the token carries `read` or `read:statuses`, as the home timeline asks
func hasHomeTimelineScope(scopes []string) bool {

	for _, scope := range scopes {
		if (scope == "read") || (scope == "read:statuses") {
			return true
		}
	}

	return false
}
