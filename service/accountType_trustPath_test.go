package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/asnormalizer"
	"github.com/EmissarySocial/emissary/tools/assanitizer"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
)

// TestAccountType_SurvivesTheClientStack sends a writer's actor document through the two layers every remote
// load passes, the sanitizer and the normalizer, and reads its account type back.  The type was published as
// "emissary:accountType", which the sanitizer strips, so every remote writer read as standard.
func TestAccountType_SurvivesTheClientStack(t *testing.T) {

	for _, accountType := range []string{model.AccountTypeWriter, model.AccountTypeJournalist, model.AccountTypeCreator, model.AccountTypeOrganization} {

		user := model.NewUser()
		user.ProfileURL = "https://writer.example/@writer"
		user.AccountType = accountType

		value := map[string]any(user.GetJSONLD())
		assanitizer.Strip(value, model.NamespaceEmissary)
		normalized := asnormalizer.Actor(streams.NewDocument(value))

		read, isBot := model.AccountTypeOfActor(streams.NewDocument(normalized))
		require.Equal(t, accountType, read, accountType)
		require.False(t, isBot)
	}
}
