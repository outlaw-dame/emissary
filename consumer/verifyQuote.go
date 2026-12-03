package consumer

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// VerifyQuote checks whether the author of the post a newsfeed item quotes consented to the quote (FEP-044f's
// stamp, or FEP-dd4b's shares collection), and records the answer on the item (service.NewsFeed.VerifyQuote).
// Following.SaveNewsItem queues it post-commit, signed per item, quote, and stamp.  Its one write is a
// conditional update on the item.
func VerifyQuote(factory *service.Factory, session data.Session, user *model.User, args mapof.Any) queue.Result {

	const location = "consumer.VerifyQuote"

	url := args.GetString("url")

	if url == "" {
		return queue.Failure(derp.BadRequest(location, "url is required"))
	}

	client := factory.ActivityStream().UserClient(user.UserID)
	err := factory.NewsFeed().VerifyQuote(session, client, user.UserID, url)

	if err == nil {
		return queue.Success()
	}

	// RULE: 429 first, because derp.IsClientError covers it too.  The host is throttling, not refusing.
	if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
		return queue.Requeue(delay)
	}

	// RULE: A quoting post that is gone, or that the User's rules refuse, has nothing left to verify
	if derp.IsClientError(err) {
		log.Debug().Str("location", location).Str("url", url).Err(err).Msg("Dropping a quote that cannot be verified")
		return queue.Success()
	}

	return queue.Error(derp.Wrap(err, location, "Verifying quote", url))
}
