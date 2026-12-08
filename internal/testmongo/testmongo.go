// Package testmongo decides what a MongoDB-backed test does when no usable database is reachable.
package testmongo

import (
	"os"
	"testing"
)

// RequireEnv names the environment variable that turns "skip" into "fail".
// CI sets it so that a broken or missing database cannot silently drop test coverage.
const RequireEnv = "REQUIRE_MONGO"

// Required reports whether unavailable MongoDB must fail tests instead of skipping them.
func Required() bool {
	return os.Getenv(RequireEnv) == "1"
}

// Unavailable skips the calling test, or fails it when REQUIRE_MONGO=1.
// The arguments are formatted like testing.T.Skip.
func Unavailable(t testing.TB, args ...any) {
	t.Helper()

	if Required() {
		t.Fatal(append([]any{"MongoDB is required (" + RequireEnv + "=1) but unavailable: "}, args...)...)
	}

	t.Skip(args...)
}
