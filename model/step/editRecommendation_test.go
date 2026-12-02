package step

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestNewEditRecommendation defaults to "add", accepts the four actions, and refuses anything else at load
func TestNewEditRecommendation(t *testing.T) {

	parsed, err := New(mapof.Any{"do": "edit-recommendation"}, nil)
	require.NoError(t, err)
	require.Equal(t, EditRecommendation{Action: EditRecommendationActionAdd}, parsed)

	for _, action := range []string{"add", "update", "delete", "sort"} {
		parsed, err := New(mapof.Any{"do": "edit-recommendation", "action": action}, nil)
		require.NoError(t, err, action)
		require.Equal(t, action, parsed.(EditRecommendation).Action)
	}

	_, err = New(mapof.Any{"do": "edit-recommendation", "action": "replace"}, nil)
	require.Error(t, err)

	parsed, err = New(mapof.Any{"do": "remove-recommendation-self"}, nil)
	require.NoError(t, err)
	require.Equal(t, "remove-recommendation-self", parsed.Name())
}

// TestNewRemoveFeatureSelf parses the step that revokes a FeatureAuthorization
func TestNewRemoveFeatureSelf(t *testing.T) {
	parsed, err := New(mapof.Any{"do": "remove-feature-self"}, nil)
	require.NoError(t, err)
	require.Equal(t, RemoveFeatureSelf{}, parsed)
	require.Equal(t, "remove-feature-self", parsed.Name())
}
