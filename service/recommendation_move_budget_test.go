package service

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
)

// resetMoveReloads gives a test a full forced-read budget and a clock it controls, and restores both after
func resetMoveReloads() {
	moveReloads.mutex.Lock()
	moveReloads.window = time.Time{}
	moveReloads.used = 0
	moveReloads.mutex.Unlock()
	moveReloadClock = time.Now
}

// optionRecorder notes whether each load it was given forced a reload
type optionRecorder struct {
	forced []bool
}

func (recorder *optionRecorder) SetRootClient(streams.Client) {}
func (recorder *optionRecorder) Save(streams.Document) error  { return nil }
func (recorder *optionRecorder) Delete(string) error          { return nil }

func (recorder *optionRecorder) Load(_ string, options ...any) (streams.Document, error) {
	recorder.forced = append(recorder.forced, ascache.NewLoadConfig(options...).IsWriteOnly())
	return streams.NilDocument(), nil
}

// TestMoveReloadBudget_AllowsOnlyTheBudgetPerMinute counts reads in a window and starts a new one a minute later
func TestMoveReloadBudget_AllowsOnlyTheBudgetPerMinute(t *testing.T) {

	var budget moveReloadBudget
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	for range MoveReloadBudgetPerMinute {
		require.True(t, budget.allow(start))
	}

	require.False(t, budget.allow(start))
	require.False(t, budget.allow(start.Add(59*time.Second)), "still the same minute")
	require.True(t, budget.allow(start.Add(time.Minute)), "a new minute has its own budget")
}

// TestLoadMoveDocument_ForcesAReloadWhileTheBudgetLasts reads past the cache within the budget, and falls back to
// an ordinary cached load once it is spent, so a peer that names many targets cannot make more forced reads
func TestLoadMoveDocument_ForcesAReloadWhileTheBudgetLasts(t *testing.T) {

	resetMoveReloads()
	t.Cleanup(resetMoveReloads)

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	moveReloadClock = func() time.Time { return now }

	recorder := &optionRecorder{}

	for range MoveReloadBudgetPerMinute {
		_, err := LoadMoveDocument(recorder, "https://a.example/users/a")
		require.NoError(t, err)
	}

	_, err := LoadMoveDocument(recorder, "https://b.example/users/b")
	require.NoError(t, err)

	require.Len(t, recorder.forced, MoveReloadBudgetPerMinute+1)

	for _, forced := range recorder.forced[:MoveReloadBudgetPerMinute] {
		require.True(t, forced)
	}

	require.False(t, recorder.forced[MoveReloadBudgetPerMinute], "past the budget the cache answers")

	now = now.Add(time.Minute)
	_, err = LoadMoveDocument(recorder, "https://b.example/users/b")
	require.NoError(t, err)
	require.True(t, recorder.forced[MoveReloadBudgetPerMinute+1], "the next minute forces again")
}

// TestMoveDocumentMinAge_IsNotLooserThanHalfTheCacheDefault records the limit chosen: 30 seconds, so a remote
// peer can provoke at most twice what the cache's one minute default allows
func TestMoveDocumentMinAge_IsNotLooserThanHalfTheCacheDefault(t *testing.T) {
	require.GreaterOrEqual(t, MoveDocumentMinAge, 30*time.Second)
}
