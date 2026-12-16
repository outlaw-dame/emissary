package mastodon

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
)

// followedTagsLimit returns the page size for followed_tags: Mastodon's default of 100, at most 200
func followedTagsLimit(limit int64) int64 {

	if limit <= 0 {
		return 100
	}

	if limit > 200 {
		return 200
	}

	return limit
}

// https://docs.joinmastodon.org/methods/followed_tags/
//
// GetFollowedTags lists the hashtags the caller follows, newest first, paged by the time each was
// followed (Link header max_id/min_id).
func GetFollowedTags(serverFactory *server.Factory) func(model.Authorization, txn.GetFollowedTags) ([]object.Tag, toot.PageInfo, error) {

	const location = "handler.mastodon.GetFollowedTags"

	return func(auth model.Authorization, t txn.GetFollowedTags) ([]object.Tag, toot.PageInfo, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return nil, toot.PageInfo{}, err
		}

		defer cancel()

		limit := followedTagsLimit(t.Limit)

		tagFollows, err := factory.TagFollow().QueryByUser(session, auth.UserID, queryExpression(t), option.MaxRows(peekLimit(limit)))

		if err != nil {
			return nil, toot.PageInfo{}, derp.Wrap(err, location, "Querying followed tags")
		}

		tagFollows, hasMore := trimPage(tagFollows, limit, model.TagFollow.GetRank)

		result := make([]object.Tag, len(tagFollows))
		dates := make([]int64, len(tagFollows))

		for index, tagFollow := range tagFollows {
			result[index] = tagFollow.Toot(factory.Host())
			dates[index] = tagFollow.CreateDate
		}

		// A cursor is the follow's creation time, which is all the query compares
		return result, datePageInfo(dates, hasMore), nil
	}
}
