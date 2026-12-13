package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestAuthorizedMembers keeps only the rows anyone may see whose account consented, as the FeaturedCollection does
func TestAuthorizedMembers(t *testing.T) {

	authorized := model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "a", FeatureState: model.FeatureStateAuthorized, FeatureAuthorization: "https://remote.example/stamps/1"}}
	pending := model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "b", FeatureState: model.FeatureStatePending}}
	never := model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "c"}}
	hidden := authorized
	hidden.ActorID = "d"
	hidden.IsOptedOut = true

	result := authorizedMembers([]model.RecommendationItem{authorized, pending, never, hidden})
	require.Len(t, result, 1)
	require.Equal(t, "a", result[0].ActorID)
}
