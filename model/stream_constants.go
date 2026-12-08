package model

// Sharing status tokens returned by Stream.SharingStatus
const (
	SharingStatusPublic        = "PUBLIC"
	SharingStatusAuthenticated = "AUTHENTICATED"
	SharingStatusCircles       = "CIRCLES"
	SharingStatusOwners        = "OWNERS"
)

// Reply policies stored in Stream.ReplyPolicy.  An empty policy means "everyone", so every
// Stream saved before the field existed keeps accepting replies.
const (
	ReplyPolicyEveryone = "everyone"
	ReplyPolicyNobody   = "nobody"
)

// Quote policies stored in Stream.QuotePolicy, Stream.QuotePolicyDefault, and User.QuotePolicy
// (FEP-044f), as Mastodon 4.5 names them: "Anyone", "Followers only", and "Just me".  An empty policy
// means "use the default", and with no default "everyone", so every public Stream saved before the field
// existed may be quoted, as its published policy says.
const (
	QuotePolicyEveryone  = "everyone"
	QuotePolicyFollowers = "followers"
	QuotePolicyNobody    = "nobody"
)

// QuotePolicies returns every quote policy a form may store, with "" (use the default) first
func QuotePolicies() []string {
	return []string{"", QuotePolicyEveryone, QuotePolicyFollowers, QuotePolicyNobody}
}
