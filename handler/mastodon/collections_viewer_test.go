package mastodon

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestWithoutExcluded drops every member the viewer blocks or mutes, and every member who blocks the viewer,
// and keeps the rest in the list's order
func TestWithoutExcluded(t *testing.T) {

	items := []model.RecommendationItem{
		{Recommendation: model.Recommendation{ActorID: "https://local.example/@friend"}},
		{Recommendation: model.Recommendation{ActorID: "https://remote.example/users/blocked"}},
		{Recommendation: model.Recommendation{ActorID: "https://local.example/@blocker"}},
		{Recommendation: model.Recommendation{ActorID: "https://remote.example/users/fine"}},
		{Recommendation: model.Recommendation{ActorID: "https://remote.example/users/muted"}},
	}

	filtered := map[string]bool{"https://remote.example/users/blocked": true, "https://remote.example/users/muted": true}
	blocking := map[string]bool{"https://local.example/@blocker": true}

	actors := func(items []model.RecommendationItem) []string {
		result := make([]string, 0, len(items))
		for _, item := range items {
			result = append(result, item.ActorID)
		}
		return result
	}

	require.Equal(t, []string{"https://local.example/@friend", "https://remote.example/users/fine"}, actors(withoutExcluded(items, filtered, blocking)))

	// An anonymous request reads no rule, so nothing is dropped
	require.Equal(t, actors(items), actors(withoutExcluded(items, nil, nil)))
}
