package model

import "github.com/benpate/toot/object"

// QuotePolicyLabel returns the plain words a person reads for a quote policy, as Mastodon 4.5 labels its
// choices: "Anyone", "Followers only", "Just me"
func QuotePolicyLabel(policy string) string {

	switch ChosenQuotePolicy(policy) {

	case QuotePolicyFollowers:
		return "Followers only"

	case QuotePolicyNobody:
		return "Just me"
	}

	return "Anyone"
}

// MastodonQuotePolicy returns a quote policy as the Mastodon API names it: "public", "followers", or "nobody"
// (Status `quote_approval_policy`, Preferences `posting:default:quote_policy`)
func MastodonQuotePolicy(policy string) string {

	switch ChosenQuotePolicy(policy) {

	case QuotePolicyFollowers:
		return "followers"

	case QuotePolicyNobody:
		return "nobody"
	}

	return "public"
}

// QuotePolicyFromMastodon returns the quote policy a Mastodon API value names, and FALSE for a value Mastodon
// does not define
func QuotePolicyFromMastodon(value string) (string, bool) {

	switch value {

	case "public":
		return QuotePolicyEveryone, true

	case "followers":
		return QuotePolicyFollowers, true

	case "nobody":
		return QuotePolicyNobody, true
	}

	return "", false
}

// QuoteApprovalToot returns a Stream's quote policy as Mastodon's QuoteApproval entity
// (https://docs.joinmastodon.org/entities/QuoteApproval/): `automatic` names "public" or "followers", or
// nothing when only the author may quote, and `manual` is always empty, because Emissary has no manual
// review.  `current_user` is "denied" until a viewer is known (see the Mastodon handler), because a client
// must not offer a Quote button it cannot honor.
func (stream Stream) QuoteApprovalToot() *object.QuoteApproval {

	automatic := []string{}

	switch stream.EffectiveQuotePolicy() {

	case QuotePolicyEveryone:
		automatic = []string{"public"}

	case QuotePolicyFollowers:
		automatic = []string{"followers"}
	}

	return &object.QuoteApproval{
		Automatic:   automatic,
		Manual:      []string{},
		CurrentUser: "denied",
	}
}

// InteractionSummary returns one short line saying who may reply to and quote a post, so a template shows the
// current state at a glance: "Anyone can reply · Followers can quote".
func InteractionSummary(acceptsReplies bool, quotePolicy string) string {

	replies := "No replies"

	if acceptsReplies {
		replies = "Anyone can reply"
	}

	quotes := "Anyone can quote"

	switch ChosenQuotePolicy(quotePolicy) {

	case QuotePolicyFollowers:
		quotes = "Followers can quote"

	case QuotePolicyNobody:
		quotes = "No quotes"
	}

	return replies + " · " + quotes
}
