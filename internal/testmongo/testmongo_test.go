package testmongo

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequired(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "true": false, "1": true} {
		t.Setenv(RequireEnv, value)
		require.Equal(t, want, Required(), "value %q", value)
	}
}

func TestUnavailableSkipsByDefault(t *testing.T) {
	t.Setenv(RequireEnv, "")
	t.Run("skips", func(t *testing.T) {
		Unavailable(t, "no database")
		t.Fatal("Unavailable should have stopped the test")
	})
}
