package model

import "github.com/benpate/hannibal/vocab"

// Search scopes stored in Stream.SearchScope (FEP-268d).  They narrow who may find a User's own posts in
// search; none of them widens it.  An empty scope inherits: the post follows its author's account default
// (`isIndexable`), so every Stream saved before the field existed is unchanged.
const (
	SearchScopeInherit   = ""
	SearchScopePublic    = "public"
	SearchScopeFollowers = "followers"
	SearchScopeNone      = "none"
)

// SearchScopes returns every value Stream.SearchScope may hold, the empty "inherit" first
func SearchScopes() []string {
	return []string{SearchScopeInherit, SearchScopePublic, SearchScopeFollowers, SearchScopeNone}
}

// SearchScopesNarrowerThanPublic returns the stored scopes that keep a post out of public search
func SearchScopesNarrowerThanPublic() []string {
	return []string{SearchScopeFollowers, SearchScopeNone}
}

// searchScopeWidth orders the scopes from narrowest (0) to widest.  An unknown value is the narrowest,
// so a value written by a newer server never widens anything here.
func searchScopeWidth(scope string) int {

	switch scope {
	case SearchScopePublic:
		return 2
	case SearchScopeFollowers:
		return 1
	default:
		return 0
	}
}

// narrowerSearchScope returns the narrower of two scopes, by its canonical name, so an unknown value
// reads as none
func narrowerSearchScope(a string, b string) string {

	switch min(searchScopeWidth(a), searchScopeWidth(b)) {
	case 2:
		return SearchScopePublic
	case 1:
		return SearchScopeFollowers
	default:
		return SearchScopeNone
	}
}

// UserSearchScope returns a User's account default: public when they consent to search, and otherwise
// none.  A missing author (nil) is none, which fails closed.
func UserSearchScope(author *User) string {

	if (author != nil) && UserConsentsToSearch(author) {
		return SearchScopePublic
	}

	return SearchScopeNone
}

// StreamSearchScope returns who may find a Stream in search, as it is published: the Stream's own scope
// (or its author's default when it inherits), capped by the author's default and by its audience.  A
// Stream that anonymous visitors cannot view is "none": only its audience could see it, and FEP-268d's
// placeholder for "nobody else" is the author.  The result is never wider than the account default.
func StreamSearchScope(stream *Stream, author *User) string {

	accountDefault := UserSearchScope(author)

	if !stream.DefaultAllowAnonymous() {
		return SearchScopeNone
	}

	if stream.SearchScope == SearchScopeInherit {
		return accountDefault
	}

	return narrowerSearchScope(stream.SearchScope, accountDefault)
}

// StreamSearchScopeAllowsPublic reports whether a Stream's own scope lets it be offered to public search.
// It reads only the Stream: the author's consent and the audience are checked by the callers that already
// hold them (StreamIsSearchable, the search index, and the read-time checks).
func StreamSearchScopeAllowsPublic(stream *Stream) bool {
	return (stream.SearchScope == SearchScopeInherit) || (stream.SearchScope == SearchScopePublic)
}

// StreamSearchableBy returns a User's post's FEP-268d `searchableBy`, or nil when it inherits its author's
// actor value and so publishes none.
//
//   - A Stream that is not public names its author, whatever its scope: FEP-268d lets an empty value
//     inherit the actor's, which may be the public, so a private post must say so itself.
//   - A public Stream whose effective scope is its author's default publishes nothing, and inherits.
//   - A narrower scope names the author's followers collection, or the author alone.
//
// It is never an empty list, which JSON-LD reads as no value, and which a signature does not cover.
// A nil author fails closed, to the author alone.  A Stream with no author id publishes nothing.
func StreamSearchableBy(stream *Stream, author *User) []string {

	attributedTo := stream.AttributedTo.ProfileURL

	if attributedTo == "" {
		return nil
	}

	if (author == nil) || !stream.DefaultAllowAnonymous() {
		return []string{attributedTo}
	}

	effective := StreamSearchScope(stream, author)

	if effective == UserSearchScope(author) {
		return nil
	}

	switch effective {

	case SearchScopePublic:
		return []string{vocab.NamespaceActivityStreamsPublic}

	case SearchScopeFollowers:
		if followers := author.ActivityPubFollowersURL(); followers != "" {
			return []string{followers}
		}
	}

	return []string{attributedTo}
}
