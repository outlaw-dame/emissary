package model

import (
	"slices"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
)

// Account types: what kind of account a User says they are.  A User picks one when they set up
// their profile (Qwerty's onboarding asks), and it decides which Newsfeed segment their posts
// land in for the people who follow them.  An empty value reads as AccountTypeStandard, so every
// User saved before the field existed is a standard account.
const (
	// AccountTypeStandard is a person who reads, posts notes, and follows others.  The default.
	AccountTypeStandard = "standard"

	// AccountTypeWriter publishes long-form writing, often as a publication with free or paid tiers.
	AccountTypeWriter = "writer"

	// AccountTypeJournalist is a professional account: a journalist or staff member, often on a
	// server their employer runs.
	AccountTypeJournalist = "journalist"

	// AccountTypeCreator publishes media (podcasts, video, art) with free or paid tiers.
	AccountTypeCreator = "creator"

	// AccountTypeOrganization is a publication or other organization.  It federates as an
	// ActivityStreams Organization.
	AccountTypeOrganization = "organization"
)

// AccountTypeProperty is the actor property that carries an account type to other servers.  It is a plain
// term, declared in the actor's @context (ContextAccountType), never "emissary:accountType": every remote load
// passes through assanitizer, which strips the reserved "emissary:" namespace at the trust boundary, so a
// prefixed property would never reach the server reading it.  Only
// servers that understand it read it; everyone else sees the actor's ordinary `type`.
const AccountTypeProperty = "accountType"

// ContextAccountType declares the accountType term for JSON-LD readers, under Emissary's own namespace
var ContextAccountType = map[string]any{
	AccountTypeProperty: "https://emissary.dev/ns#accountType",
}

// AccountTypes returns every account type, in the order a form lists them.
func AccountTypes() []string {
	return []string{
		AccountTypeStandard,
		AccountTypeWriter,
		AccountTypeJournalist,
		AccountTypeCreator,
		AccountTypeOrganization,
	}
}

// NormalizeAccountType returns the account type as stored, reading an empty or unknown value as
// AccountTypeStandard, so a missing value and a value from a newer server both fail closed.
func NormalizeAccountType(accountType string) string {

	if slices.Contains(AccountTypes(), accountType) {
		return accountType
	}

	return AccountTypeStandard
}

// PublicationAccountTypes returns the account types whose posts belong in a reader's Subscriptions
func PublicationAccountTypes() []string {
	return []string{AccountTypeWriter, AccountTypeJournalist, AccountTypeCreator, AccountTypeOrganization}
}

// IsPublicationAccountType returns TRUE for the account types whose posts belong in a reader's
// Subscriptions: writers, journalists, creators, and organizations.  Following one of them shows
// only their free and public posts; subscribing adds whatever their subscribers can see.
func IsPublicationAccountType(accountType string) bool {

	return slices.Contains(PublicationAccountTypes(), accountType)
}

// AccountTypeOfActor reads the account type and automation flag from a remote actor document.
// A declared `accountType` wins; otherwise an ActivityStreams Organization is an
// organization and everyone else is standard.  An Application or Service actor is automated,
// whatever its account type, as Mastodon reads `bot`.
func AccountTypeOfActor(actor streams.Document) (accountType string, isBot bool) {

	actorType := actor.Type()
	isBot = (actorType == vocab.ActorTypeApplication) || (actorType == vocab.ActorTypeService)

	if declared := actor.Get(AccountTypeProperty).String(); declared != "" {
		return NormalizeAccountType(declared), isBot
	}

	if actorType == vocab.ActorTypeOrganization {
		return AccountTypeOrganization, isBot
	}

	return AccountTypeStandard, isBot
}

// ActorTypeOfAccountType returns the ActivityStreams actor type a User federates as.
func ActorTypeOfAccountType(accountType string) string {

	if accountType == AccountTypeOrganization {
		return vocab.ActorTypeOrganization
	}

	return vocab.ActorTypePerson
}

// PublishesCollection returns TRUE when this User's Recommends list is a Collection that others may read: a
// public publication that has not moved away and has not been deleted.  Whether the list holds anything
// anyone may see is a separate question.
func (user User) PublishesCollection() bool {
	return user.IsPublic && user.IsPublication() && (user.MovedTo == "") && !user.IsDeleted()
}

// RefusesRecommendation returns TRUE when this User may not be carried by a Recommends list: they turned off
// "Let publications recommend me", made their profile private, or do not let search engines index it.  The last
// is the User's own `isIndexable` setting, which their actor publishes as `indexable`, and a remote account that
// publishes `indexable: false` is refused the same way (model.RemoteProfile.RefusesRecommendation).  Adding
// to a list, listing, the owner's flags and the Collection reader all ask this one question, so none of them can
// disagree about a local account.  It reads only the User, so the answer changes the moment the User does.
func (user User) RefusesRecommendation() bool {
	return user.NoRecommend || !user.IsPublic || !user.IsIndexable
}

// IsPublication returns TRUE when this User's account type is a publication's (writer, journalist,
// creator, or organization).  Only a publication keeps a Recommends list, or may appear on one.
func (user User) IsPublication() bool {
	return IsPublicationAccountType(NormalizeAccountType(user.AccountType))
}
