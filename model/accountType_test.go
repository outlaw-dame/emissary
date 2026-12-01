package model

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/schema"
	"github.com/stretchr/testify/require"
)

// TestNormalizeAccountType reads a missing or unknown value as a standard account
func TestNormalizeAccountType(t *testing.T) {

	for _, accountType := range AccountTypes() {
		require.Equal(t, accountType, NormalizeAccountType(accountType))
	}

	require.Equal(t, AccountTypeStandard, NormalizeAccountType(""))
	require.Equal(t, AccountTypeStandard, NormalizeAccountType("emperor"))
}

// TestIsPublicationAccountType lists exactly the types whose posts go to Subscriptions
func TestIsPublicationAccountType(t *testing.T) {

	expected := map[string]bool{
		AccountTypeStandard:     false,
		AccountTypeWriter:       true,
		AccountTypeJournalist:   true,
		AccountTypeCreator:      true,
		AccountTypeOrganization: true,
		"":                      false,
	}

	for accountType, isPublication := range expected {
		require.Equal(t, isPublication, IsPublicationAccountType(accountType), accountType)
	}
}

// TestAccountTypeOfActor reads a declared type first, then the actor's own type
func TestAccountTypeOfActor(t *testing.T) {

	actor := func(value mapof.Any) streams.Document { return streams.NewDocument(value) }

	cases := []struct {
		name        string
		value       mapof.Any
		accountType string
		isBot       bool
	}{
		{"Person", mapof.Any{"type": vocab.ActorTypePerson}, AccountTypeStandard, false},
		{"Organization", mapof.Any{"type": vocab.ActorTypeOrganization}, AccountTypeOrganization, false},
		{"Declared writer", mapof.Any{"type": vocab.ActorTypePerson, AccountTypeProperty: AccountTypeWriter}, AccountTypeWriter, false},
		{"Declared beats Organization", mapof.Any{"type": vocab.ActorTypeOrganization, AccountTypeProperty: AccountTypeJournalist}, AccountTypeJournalist, false},
		{"Unknown declared", mapof.Any{"type": vocab.ActorTypePerson, AccountTypeProperty: "emperor"}, AccountTypeStandard, false},
		{"Service", mapof.Any{"type": vocab.ActorTypeService}, AccountTypeStandard, true},
		{"Application", mapof.Any{"type": vocab.ActorTypeApplication, AccountTypeProperty: AccountTypeCreator}, AccountTypeCreator, true},
	}

	for _, test := range cases {
		accountType, isBot := AccountTypeOfActor(actor(test.value))
		require.Equal(t, test.accountType, accountType, test.name)
		require.Equal(t, test.isBot, isBot, test.name)
	}
}

// TestFollowing_IsPublication combines the signals the Following itself carries
func TestFollowing_IsPublication(t *testing.T) {

	following := NewFollowing()
	require.False(t, following.IsPublication(), "a plain follow of a standard account")

	following.AccountType = AccountTypeCreator
	require.True(t, following.IsPublication(), "a declared creator")

	following = NewFollowing()
	following.Relation = FollowingRelationSubscribe
	require.True(t, following.IsPublication(), "the User chose Subscribe")

	following = NewFollowing()
	following.HasArticles = true
	require.True(t, following.IsPublication(), "the account publishes Articles")

	following.IsBot = true
	following.AccountType = AccountTypeWriter
	following.Relation = FollowingRelationSubscribe
	require.False(t, following.IsPublication(), "an automated account never joins Subscriptions")
}

// TestUser_JSONLD_AccountType publishes the account type, and an organization as an Organization
func TestUser_JSONLD_AccountType(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	jsonld := user.GetJSONLD()
	require.Equal(t, vocab.ActorTypePerson, jsonld[vocab.PropertyType])
	require.NotContains(t, jsonld, AccountTypeProperty, "a standard User's actor is unchanged")

	user.AccountType = AccountTypeOrganization
	jsonld = user.GetJSONLD()
	require.Equal(t, vocab.ActorTypeOrganization, jsonld[vocab.PropertyType])
	require.Equal(t, AccountTypeOrganization, jsonld[AccountTypeProperty])

	// And a round trip through another Emissary reads it back
	accountType, isBot := AccountTypeOfActor(streams.NewDocument(map[string]any(jsonld)))
	require.Equal(t, AccountTypeOrganization, accountType)
	require.False(t, isBot)
}

// TestUserSchema_AccountType refuses an account type outside the list, and accepts an empty one
func TestUserSchema_AccountType(t *testing.T) {

	user := NewUser()
	user.DisplayName = "Reader"
	user.EmailAddress = "reader@example.test"
	user.Username = "reader"
	userSchema := schema.New(UserSchema())

	for _, accountType := range append(AccountTypes(), "") {
		user.AccountType = accountType
		_, err := userSchema.Validate(&user)
		require.NoError(t, err, accountType)
	}

	user.AccountType = "emperor"
	_, err := userSchema.Validate(&user)
	require.Error(t, err)
}
