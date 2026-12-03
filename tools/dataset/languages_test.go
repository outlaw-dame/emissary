package dataset

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestLanguages_AreStoredForm requires every offered language to be what model stores (NormalizeLanguage
// returns it unchanged), each once, so a value picked in a form is the value saved and compared
func TestLanguages_AreStoredForm(t *testing.T) {

	seen := map[string]bool{}

	for _, code := range Languages() {
		normalized, ok := model.NormalizeLanguage(code.Value)
		require.True(t, ok, code.Value)
		require.Equal(t, code.Value, normalized)
		require.False(t, seen[code.Value], "listed twice: %s", code.Value)
		require.NotEmpty(t, code.Label)
		seen[code.Value] = true
	}

	// The onboarding chips come first, Welsh, Arabic, and Hindi among them
	require.Equal(t, "cy", Languages()[8].Value)
	require.Equal(t, "ar", Languages()[9].Value)
	require.Equal(t, "hi", Languages()[10].Value)

	// A copy, so a caller that sorts it cannot reorder the list for everyone
	first := Languages()
	first[0].Value = "xx"
	require.Equal(t, "en", Languages()[0].Value)
}

// TestRegions_MatchModel requires the offered continents to be exactly the ones a User may store
func TestRegions_MatchModel(t *testing.T) {

	values := make([]string, 0)

	for _, code := range Regions() {
		values = append(values, code.Value)
	}

	require.Equal(t, model.Regions(), values)
}
