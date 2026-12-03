package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// fakeConsent answers AuthorConsents with fixed values
type fakeConsent struct {
	consents bool
	err      error
}

func (fake fakeConsent) AuthorConsents(data.Session, *model.SearchResult) (bool, error) {
	return fake.consents, fake.err
}

// TestSendSearchResult_AuthorConsent: a result whose author does not consent to search when the task
// runs is sent to nobody and ends successfully; consent that cannot be read is retried
func TestSendSearchResult_AuthorConsent(t *testing.T) {

	searchResult := model.NewSearchResult()
	searchResult.URL = "https://example.com/post"

	send, _ := searchResultMaySend(fakeConsent{consents: true}, nil, &searchResult)
	require.True(t, send)

	send, result := searchResultMaySend(fakeConsent{consents: false}, nil, &searchResult)
	require.False(t, send)
	require.Equal(t, queue.Success(), result)

	send, result = searchResultMaySend(fakeConsent{err: derp.Internal("test", "database down")}, nil, &searchResult)
	require.False(t, send)
	require.Error(t, result.Error)
}

// TestPreProcessor_SearchAuthorConsent pins the cleanup task's priority
func TestPreProcessor_SearchAuthorConsent(t *testing.T) {
	task := queue.NewTask(service.TaskSearchAuthorConsent, nil)
	task.Priority = -1
	require.NoError(t, PreProcessor(&task))
	require.Equal(t, 64, task.Priority)
}
