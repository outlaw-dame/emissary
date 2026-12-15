package tests

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeGit stands in for git on PATH.  `init` and `checkout` succeed; `fetch` appends a line to $FAKE_GIT_LOG,
// prints $FAKE_GIT_ERROR to stderr and exits with $FAKE_GIT_STATUS.  The script under test only ever calls git
// through PATH, so this exercises its retry rules with no network.
const fakeGit = `#!/bin/bash
case " $* " in
*" fetch "*)
	echo fetch >> "$FAKE_GIT_LOG"
	printf '%s\n' "$FAKE_GIT_ERROR" >&2
	exit "${FAKE_GIT_STATUS:-128}"
	;;
esac
exit 0
`

// TestFetchScript_RetriesOnlyWhatRetryingCanFix runs the real script against a git whose fetch always fails with
// a given message, and counts the attempts.  A ref that is not there, a 404, a refused login and anything
// unrecognized fail on the first try.  A network fault, a timeout or a 5xx is tried four times.
func TestFetchScript_RetriesOnlyWhatRetryingCanFix(t *testing.T) {

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}

	script, err := filepath.Abs("fetch-siblings.sh")
	require.NoError(t, err)

	cases := []struct {
		name     string
		message  string
		status   string
		attempts int
	}{
		{"unknown ref", "fatal: couldn't find remote ref 0123456789abcdef0123456789abcdef01234567", "128", 1},
		{"not our ref", "fatal: remote error: upload-pack: not our ref 0123456789abcdef0123456789abcdef01234567", "128", 1},
		{"unadvertised object", "error: Server does not allow request for unadvertised object 0123456789abcdef0123456789abcdef01234567", "128", 1},
		{"404", "fatal: unable to access 'https://github.com/EmissarySocial/atlas.git/': The requested URL returned error: 404", "128", 1},
		{"403", "fatal: unable to access 'https://github.com/EmissarySocial/atlas.git/': The requested URL returned error: 403", "128", 1},
		{"login wanted", "fatal: could not read Username for 'https://github.com': terminal prompts disabled", "128", 1},
		{"not recognized", "something nobody has seen before", "1", 1},
		{"500", "fatal: unable to access 'https://github.com/EmissarySocial/atlas.git/': The requested URL returned error: 500", "128", 4},
		{"503", "fatal: unable to access 'https://github.com/EmissarySocial/atlas.git/': The requested URL returned error: 503", "128", 4},
		{"no DNS", "fatal: unable to access 'https://github.com/EmissarySocial/atlas.git/': Could not resolve host: github.com", "128", 4},
		{"connection reset", "error: RPC failed; curl 56 Recv failure: Connection reset by peer", "128", 4},
		{"timeout", "", "124", 4},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {

			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			require.NoError(t, os.Mkdir(bin, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(fakeGit), 0o700)) // #nosec G306 -- a test helper that must be executable

			list := filepath.Join(dir, "list.txt")
			require.NoError(t, os.WriteFile(list, []byte("atlas https://github.com/EmissarySocial/atlas.git 0123456789abcdef0123456789abcdef01234567\n"), 0o600))

			log := filepath.Join(dir, "fetches.log")
			target := filepath.Join(dir, "target")

			command := exec.Command(bash, script) // #nosec G204 -- bash is resolved by LookPath, and the script is this package's own
			command.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"SIBLINGS_FILE="+list, "SIBLINGS_DIR="+target,
				"FETCH_SIBLINGS_DELAY=0",
				"FAKE_GIT_LOG="+log, "FAKE_GIT_ERROR="+test.message, "FAKE_GIT_STATUS="+test.status,
			)

			var stderr bytes.Buffer
			command.Stderr = &stderr

			require.Error(t, command.Run(), "the script should fail when every fetch fails")
			require.Contains(t, stderr.String(), "could not fetch")

			content, err := os.ReadFile(log) // #nosec G304 -- a path this test built under its own temp directory
			require.NoError(t, err)
			require.Equal(t, test.attempts, strings.Count(string(content), "fetch"), "attempts for %q", test.message)

			// A failed fetch leaves nothing behind in the target
			entries, err := os.ReadDir(target)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}
