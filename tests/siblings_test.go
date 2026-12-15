package tests

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Sibling packages (atlas, bandwagon, qwertylicious) live in their own repositories.  The goldens in
// testdata/ are only valid for the commits listed in siblings.txt, which fetch-siblings.sh checks out.
//
//	SIBLINGS_DIR=<dir>    where the checkouts are (default: beside the emissary checkout, "../..")
//	REQUIRE_SIBLINGS=1    a missing sibling fails the suite instead of skipping it (CI sets this)

// siblingsFile is the pin list, read by this package and by fetch-siblings.sh
const siblingsFile = "siblings.txt"

// siblingsRoot returns the directory that holds the sibling checkouts
func siblingsRoot() string {
	if dir := os.Getenv("SIBLINGS_DIR"); dir != "" {
		return dir
	}
	return "../.."
}

// siblingPath returns a path inside the sibling checkouts, e.g. siblingPath("atlas") or
// siblingPath("qwertylicious", "qwerty-theme", "includes-head.html")
func siblingPath(elements ...string) string {
	return filepath.Join(append([]string{siblingsRoot()}, elements...)...)
}

// siblingsRequired reports whether a missing sibling should fail the suite
func siblingsRequired() bool {
	return os.Getenv("REQUIRE_SIBLINGS") == "1"
}

// siblingReporter is the part of testing.TB that skipMissingSiblingWith uses
type siblingReporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
}

// skipMissingSibling skips the test because a sibling checkout is absent, or fails it when
// REQUIRE_SIBLINGS=1 so that a broken fetch cannot turn the whole suite into skips.
func skipMissingSibling(t siblingReporter, what string) {
	t.Helper()
	skipMissingSiblingWith(t, siblingsRequired(), what)
}

func skipMissingSiblingWith(t siblingReporter, required bool, what string) {
	t.Helper()

	if required {
		t.Fatalf("%s is not checked out, and REQUIRE_SIBLINGS=1 (run tests/fetch-siblings.sh)", what)
		return
	}

	t.Skipf("%s is not checked out", what)
}

// sibling is one line of siblings.txt
type sibling struct {
	Name string
	URL  string
	SHA  string
}

var (
	siblingNamePattern = regexp.MustCompile(`^[a-z]+$`)
	siblingURLPattern  = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\.git$`)
	siblingSHAPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// parseSiblings reads a pin list, applying the same rules as fetch-siblings.sh
func parseSiblings(content []byte) ([]sibling, error) {

	var result []sibling
	seen := map[string]bool{}

	scanner := bufio.NewScanner(bytes.NewReader(content))
	for number := 1; scanner.Scan(); number++ {

		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("line %d: expected 3 fields (name url sha)", number)
		}

		entry := sibling{Name: fields[0], URL: fields[1], SHA: fields[2]}

		switch {
		case !siblingNamePattern.MatchString(entry.Name):
			return nil, fmt.Errorf("line %d: bad name", number)
		case !siblingURLPattern.MatchString(entry.URL), hasDotSegment(entry.URL):
			return nil, fmt.Errorf("line %d: bad url", number)
		case !siblingSHAPattern.MatchString(entry.SHA):
			return nil, fmt.Errorf("line %d: bad sha", number)
		case seen[entry.Name]:
			return nil, fmt.Errorf("line %d: duplicate name", number)
		}

		seen[entry.Name] = true
		result = append(result, entry)
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	if len(result) == 0 {
		return nil, fmt.Errorf("no packages listed")
	}

	return result, nil
}

// hasDotSegment reports whether the owner or repository part of a URL is "." or ".."
func hasDotSegment(url string) bool {
	for _, part := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(url, "https://github.com/"), ".git"), "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

func loadSiblings(t *testing.T) []sibling {
	t.Helper()
	content, err := os.ReadFile(siblingsFile)
	require.NoError(t, err)
	result, err := parseSiblings(content)
	require.NoError(t, err)
	return result
}

const goodSHA = "24cd1c2b3d5231e08601e1e88867aef9dd9106ec"

// badSiblingLines are rejected by both parseSiblings and fetch-siblings.sh
var badSiblingLines = map[string]string{
	"too few fields":     "atlas https://github.com/EmissarySocial/atlas.git",
	"too many fields":    "atlas https://github.com/EmissarySocial/atlas.git " + goodSHA + " extra",
	"uppercase name":     "Atlas https://github.com/EmissarySocial/atlas.git " + goodSHA,
	"path in name":       "../atlas https://github.com/EmissarySocial/atlas.git " + goodSHA,
	"digit in name":      "atlas2 https://github.com/EmissarySocial/atlas.git " + goodSHA,
	"http url":           "atlas http://github.com/EmissarySocial/atlas.git " + goodSHA,
	"other host":         "atlas https://example.com/EmissarySocial/atlas.git " + goodSHA,
	"file url":           "atlas file:///etc/passwd " + goodSHA,
	"option as url":      "atlas --upload-pack=evil " + goodSHA,
	"credentials in url": "atlas https://user:pw@github.com/EmissarySocial/atlas.git " + goodSHA,
	"missing .git":       "atlas https://github.com/EmissarySocial/atlas " + goodSHA,
	"dot owner":          "atlas https://github.com/../atlas.git " + goodSHA,
	"branch for sha":     "atlas https://github.com/EmissarySocial/atlas.git main",
	"short sha":          "atlas https://github.com/EmissarySocial/atlas.git 24cd1c2",
	"uppercase sha":      "atlas https://github.com/EmissarySocial/atlas.git " + strings.ToUpper(goodSHA),
	"sha too long":       "atlas https://github.com/EmissarySocial/atlas.git " + goodSHA + "0",
	"only comments":      "# nothing here\n",
	"duplicate name": "atlas https://github.com/EmissarySocial/atlas.git " + goodSHA + "\n" +
		"atlas https://github.com/EmissarySocial/atlas.git " + goodSHA,
}

// TestSiblingsFile_WellFormed checks the real pin list, and that every package the suite loads is pinned
func TestSiblingsFile_WellFormed(t *testing.T) {

	pinned := map[string]bool{}
	for _, entry := range loadSiblings(t) {
		pinned[entry.Name] = true
	}

	for _, group := range templateGroups {
		if group.Name == "emissary" {
			continue
		}
		require.True(t, pinned[group.Name], "%s is loaded by the suite but not pinned in %s", group.Name, siblingsFile)
	}
}

func TestParseSiblings_RejectsMalformed(t *testing.T) {
	for name, line := range badSiblingLines {
		t.Run(name, func(t *testing.T) {
			_, err := parseSiblings([]byte(line))
			require.Error(t, err)
		})
	}
}

// TestSiblings_AtPin requires every checked out sibling that is a git checkout to sit on its pin.  A
// checkout without .git (a tarball, say) cannot be verified and is allowed, unless REQUIRE_SIBLINGS=1.
func TestSiblings_AtPin(t *testing.T) {

	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	for _, entry := range loadSiblings(t) {
		t.Run(entry.Name, func(t *testing.T) {

			dir := siblingPath(entry.Name)

			if _, err := os.Stat(dir); err != nil {
				skipMissingSibling(t, dir)
			}

			if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
				if siblingsRequired() {
					t.Fatalf("%s has no .git directory, so its commit cannot be checked", dir)
				}
				t.Skipf("%s has no .git directory", dir)
			}

			output, err := exec.Command(git, "-C", dir, "rev-parse", "--verify", "HEAD").Output() // #nosec G204 -- git is resolved by LookPath, and dir is a test path
			require.NoError(t, err)
			require.Equal(t, entry.SHA, strings.TrimSpace(string(output)), "%s is not at the commit pinned in %s; run FORCE=1 tests/fetch-siblings.sh", dir, siblingsFile)
		})
	}
}

// TestFetchScript_RejectsMalformed runs the real script against bad pin lists.  It must fail before it
// fetches or creates anything.
func TestFetchScript_RejectsMalformed(t *testing.T) {

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}

	script, err := filepath.Abs("fetch-siblings.sh")
	require.NoError(t, err)

	for name, line := range badSiblingLines {
		t.Run(name, func(t *testing.T) {

			dir := t.TempDir()
			list := filepath.Join(dir, "list.txt")
			target := filepath.Join(dir, "target")
			require.NoError(t, os.WriteFile(list, []byte(line+"\n"), 0o600))

			command := exec.Command(bash, script) // #nosec G204 -- bash is resolved by LookPath, and the script is this package's own
			command.Env = append(os.Environ(), "SIBLINGS_FILE="+list, "SIBLINGS_DIR="+target)

			var stderr bytes.Buffer
			command.Stderr = &stderr

			require.Error(t, command.Run(), "script accepted %q", line)
			require.Contains(t, stderr.String(), "fetch-siblings:")
			require.NoDirExists(t, target, "script created the target before validating")
		})
	}
}

// recordingReporter stands in for a *testing.T so that a failure can be observed
type recordingReporter struct {
	failed  bool
	skipped bool
}

func (r *recordingReporter) Helper()               {}
func (r *recordingReporter) Fatalf(string, ...any) { r.failed = true }
func (r *recordingReporter) Skipf(string, ...any)  { r.skipped = true }

func TestSkipMissingSibling(t *testing.T) {

	optional := &recordingReporter{}
	skipMissingSiblingWith(optional, false, "atlas")
	require.True(t, optional.skipped)
	require.False(t, optional.failed)

	required := &recordingReporter{}
	skipMissingSiblingWith(required, true, "atlas")
	require.True(t, required.failed)
	require.False(t, required.skipped)
}
