package mastodon

import (
	"net/url"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/mentionlinks"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/toot/object"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// mentionsForStream lists the accounts a Stream mentions, as the API reports them. A mention with no
// usable profile address is completed from known(acct), and left out when that knows nothing.
func mentionsForStream(stream *model.Stream, known func(acct string) string) []object.StatusMention {

	tags := model.TagsOfType(stream.Tags, vocab.LinkTypeMention)
	result := make([]object.StatusMention, 0, len(tags))

	parsed, _ := url.Parse(stream.URL)

	for _, tag := range tags {

		if tag.Name == "" {
			continue
		}

		// An unresolved tag carries "" or a "-" placeholder, never a usable address
		href := tag.Href

		if !tag.IsResolved() {
			href = known(tag.Name)
		}

		if href == "" {
			continue
		}

		username, _, _ := strings.Cut(tag.Name, "@")

		result = append(result, object.StatusMention{
			ID:       mentionAccountID(parsed, href),
			Username: username,
			URL:      href,
			Acct:     tag.Name,
		})
	}

	return result
}

// mentionAccountID returns the account ID for a mentioned profile URL: a User's own ID when the
// profile is on this server, otherwise the encoded form used for every other account.
func mentionAccountID(origin *url.URL, profileURL string) string {

	if origin != nil && origin.Host != "" {

		if local, found := strings.CutPrefix(profileURL, origin.Scheme+"://"+origin.Host+"/@"); found {

			if _, err := primitive.ObjectIDFromHex(local); err == nil {
				return local
			}
		}
	}

	return model.EncodeRemoteAccountID(profileURL)
}

// markMentionLinks wraps each mention in status HTML in Mastodon's mention markup (see package mentionlinks)
func markMentionLinks(content string, mentions []object.StatusMention) string {
	return mentionlinks.Mark(content, mentions)
}

// mentionsForDocument lists the accounts a remote post mentions (see package mentionlinks)
func mentionsForDocument(document streams.Document) []object.StatusMention {
	return mentionlinks.ForDocument(document)
}
