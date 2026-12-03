package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestApplyCandidateLanguages reads each candidate's languages from what was already loaded, ranks without
// hiding anyone, and narrows only when the filter is strict
func TestApplyCandidateLanguages(t *testing.T) {

	localID := primitive.NewObjectID()
	local := model.NewUser()
	local.UserID = localID
	local.Languages = sliceof.String{"pt"}

	newList := func() SuggestionList {
		return SuggestionList{
			Users: map[primitive.ObjectID]model.User{localID: local},
			Profiles: map[string]model.RemoteProfile{
				"https://remote.example/users/en": {ActorID: "https://remote.example/users/en", Languages: []string{"en"}},
				"https://remote.example/users/de": {ActorID: "https://remote.example/users/de", Languages: []string{"de"}},
				"https://remote.example/users/no": {ActorID: "https://remote.example/users/no"},
			},
		}
	}

	newCandidates := func() []model.SuggestionCandidate {
		return []model.SuggestionCandidate{
			{ActorID: "https://local.example/@pt", LocalUserID: localID},
			{ActorID: "https://remote.example/users/en"},
			{ActorID: "https://remote.example/users/de"},
			{ActorID: "https://remote.example/users/no"},
			{ActorID: "https://remote.example/users/never-read"},
		}
	}

	// Ranking: nobody is removed, and each candidate knows how it compares
	list := newList()
	ranked := applyCandidateLanguages(newCandidates(), &list, model.NewLanguageFilter([]string{"pt", "en"}))
	require.Len(t, ranked, 5)
	require.Equal(t, []string{"pt"}, ranked[0].Languages)
	require.Equal(t, model.LanguageMatchYes, ranked[0].LanguageMatch)
	require.Equal(t, model.LanguageMatchYes, ranked[1].LanguageMatch)
	require.Equal(t, model.LanguageMatchOther, ranked[2].LanguageMatch)
	require.Equal(t, model.LanguageMatchUnknown, ranked[3].LanguageMatch, "a profile with no languages is neutral")
	require.Equal(t, model.LanguageMatchUnknown, ranked[4].LanguageMatch, "an account never read is neutral")

	// A reader with no languages ranks nothing
	list = newList()
	for _, candidate := range applyCandidateLanguages(newCandidates(), &list, model.LanguageFilter{}) {
		require.Equal(t, model.LanguageMatchUnknown, candidate.LanguageMatch)
	}

	// Strict (the client's own `languages`): only candidates known to match
	list = newList()
	strict := applyCandidateLanguages(newCandidates(), &list, model.LanguageFilter{Languages: []string{"en"}, Strict: true})
	require.Len(t, strict, 1)
	require.Equal(t, "https://remote.example/users/en", strict[0].ActorID)
}
