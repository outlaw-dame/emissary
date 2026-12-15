package mastodon

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/toot"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Kinds of reason a post is in For You
const (
	forYouKindFollowing = "following"
	forYouKindBoost     = "boost"
	forYouKindReaction  = "reaction"
	forYouKindTag       = "tag"
)

// forYouNameLimit is the most characters of a remote name that go into a reason
const forYouNameLimit = 80

// forYouReason tells the reader why a post is in For You.  Every part comes from the reader's own rows.
type forYouReason struct {
	Kind   string `json:"kind"`   // following, boost, reaction or tag
	Label  string `json:"label"`  // A sentence for the reader
	Source string `json:"source"` // The name or "#hashtag" behind the sentence
}

// forYouEntry is one entry of For You: a home entry, and why it is there.  Collection is always null,
// because a post a saved Collection brought belongs to Subscriptions.
type forYouEntry struct {
	homeEntry
	Reason forYouReason `json:"reason"`
}

// GetEmissaryTimeline_ForYou answers the For You timeline: the posts, boosts, reactions and hashtag matches
// that the token's User chose to follow, minus what belongs in Subscriptions (see segment=subscriptions on the
// home route).  It is ordered newest first by rank, with no score of any kind.
//
// The User is always the token's.  The page is read with one more row than asked for, and that extra row alone
// decides whether a next page exists.
func GetEmissaryTimeline_ForYou(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetEmissaryTimeline_ForYou"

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

		publicationIDs, err := publicationIDsFor(factory, session, auth.UserID)

		if err != nil {
			return derp.Wrap(err, location, "Finding publications", auth.UserID)
		}

		pager := homePager(ctx)
		limit := pageLimit(pager.Limit)

		criteria := queryExpressionWithCursors(pager, "rank", newsItemCursor(factory, session, auth.UserID)).
			And(service.ForYouCriteria(publicationIDs))

		newsItems, err := factory.NewsFeed().QueryByUserID(session, auth.UserID, criteria, option.SortDesc("rank"), option.MaxRows(limit+1))

		if err != nil {
			return derp.Wrap(err, location, "Retrieving newsItems", auth.UserID)
		}

		hasNext := int64(len(newsItems)) > limit

		if hasNext {
			newsItems = newsItems[:limit]
		}

		statuses := newsItemsToToots(factory, session, auth, newsItems)
		result := make([]forYouEntry, len(statuses))

		for index := range statuses {
			result[index] = forYouEntry{
				homeEntry: homeEntry{Status: statuses[index]},
				Reason:    reasonFor(newsItems[index]),
			}
		}

		pageInfo := toot.PageInfo{}

		if len(newsItems) > 0 {
			pageInfo.MinID = strconv.FormatInt(newsItems[0].Rank, 10)

			if hasNext {
				pageInfo.MaxID = strconv.FormatInt(newsItems[len(newsItems)-1].Rank, 10)
			}
		}

		setPageLinkHeader(ctx, pageInfo)

		return ctx.JSON(http.StatusOK, result)
	}
}

// publicationIDsFor returns the ids of the User's Followings that are publications, as the Subscriptions tab
// counts them
func publicationIDsFor(factory *service.Factory, session data.Session, userID primitive.ObjectID) ([]primitive.ObjectID, error) {

	const location = "handler.mastodon.publicationIDsFor"

	user := model.NewUser()

	if err := factory.User().LoadByID(session, userID, &user); err != nil {
		return nil, derp.Wrap(err, location, "Loading User", userID)
	}

	publications, err := factory.Following().PublicationIDs(session, &user)

	if err != nil {
		return nil, derp.Wrap(err, location, "Loading publications", userID)
	}

	result := make([]primitive.ObjectID, 0, len(publications))

	for followingID := range publications {
		result = append(result, followingID)
	}

	return result, nil
}

// reasonFor says why a NewsItem is in the User's For You, from the item's own origin and tags
func reasonFor(newsItem model.NewsItem) forYouReason {

	name := cleanReasonName(newsItem.Origin.Label)

	switch newsItem.Origin.Type {

	case model.OriginTypePrimary, model.OriginTypeReply:
		if name == "" {
			return forYouReason{Kind: forYouKindFollowing, Label: "From someone you follow"}
		}
		return forYouReason{Kind: forYouKindFollowing, Label: "From " + name + ", who you follow", Source: name}

	case model.OriginTypeAnnounce:
		if name == "" {
			return forYouReason{Kind: forYouKindBoost, Label: "Boosted by someone you follow"}
		}
		return forYouReason{Kind: forYouKindBoost, Label: "Boosted by " + name, Source: name}

	case model.OriginTypeLike:
		if name == "" {
			return forYouReason{Kind: forYouKindReaction, Label: "Liked by someone you follow"}
		}
		return forYouReason{Kind: forYouKindReaction, Label: "Liked by " + name, Source: name}
	}

	// A hashtag match (TAG origin, or nothing known about the origin)
	return tagReason(newsItem.MatchedTags)
}

// tagReason names the first (alphabetically) hashtag the User follows that matched, and counts the rest
func tagReason(tags []string) forYouReason {

	clean := make([]string, 0, len(tags))

	for _, tag := range tags {
		if tag = cleanReasonName(tag); tag != "" {
			clean = append(clean, strings.TrimPrefix(tag, "#"))
		}
	}

	if len(clean) == 0 {
		return forYouReason{Kind: forYouKindTag, Label: "From a hashtag you follow"}
	}

	sort.Strings(clean)
	source := "#" + clean[0]

	switch others := len(clean) - 1; others {
	case 0:
		return forYouReason{Kind: forYouKindTag, Label: "From " + source + ", a hashtag you follow", Source: source}
	case 1:
		return forYouReason{Kind: forYouKindTag, Label: "From " + source + " and 1 other hashtag you follow", Source: source}
	default:
		return forYouReason{Kind: forYouKindTag, Label: "From " + source + " and " + strconv.Itoa(others) + " other hashtags you follow", Source: source}
	}
}

// cleanReasonName makes remote text safe to show in a sentence: markup removed, control and direction
// override characters dropped, whitespace collapsed, and cut to forYouNameLimit characters
func cleanReasonName(value string) string {

	value = convert.SanitizeText(value)

	// bluemonday escapes what it keeps.  Turn back the entities that cannot start markup, so "Tom & Jerry"
	// is not sent as "Tom &amp; Jerry".  Angle brackets stay escaped, so the name is safe even if a client
	// puts it in HTML.
	value = unescapeReasonText(value)

	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return -1 // Bidirectional overrides and isolates
		case r == 0x200E, r == 0x200F, r == 0x061C, r == 0x200B, r == 0x200C, r == 0x200D, r == 0xFEFF:
			return -1 // Direction marks and zero width characters
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1 // C0 and C1
		}
		return r
	}, value)

	cleaned = strings.Join(strings.Fields(cleaned), " ")

	if runes := []rune(cleaned); len(runes) > forYouNameLimit {
		cleaned = strings.TrimSpace(string(runes[:forYouNameLimit]))
	}

	return cleaned
}

// unescapeReasonText undoes the entity escaping SanitizeText applies to ampersands and quotes
func unescapeReasonText(value string) string {
	return strings.NewReplacer("&amp;", "&", "&#34;", "\"", "&#39;", "'").Replace(value)
}
