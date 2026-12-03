package tests

import (
	"html/template"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// indexableDot stands in for a page builder: includes-head reads only IsIndexable
type indexableDot struct {
	indexable bool
}

func (dot indexableDot) IsIndexable() bool {
	return dot.indexable
}

// TestIncludesHead_NoIndex renders every theme's includes-head against a page that may not be indexed
// (a profile whose owner turned off isIndexable, or a Stream whose author did) and one that may.  The
// builders decide IsIndexable (build.Outbox, build.Stream, build.Theme); this checks that each theme's
// head turns that decision into the robots directive.  A sibling package that is not checked out is
// skipped, and so is a qwertylicious checkout from before its head wrote the directive
// (outlaw-dame/qwertylicious, branch qwerty/search-consent).
func TestIncludesHead_NoIndex(t *testing.T) {

	heads := map[string]string{
		"theme-default": emissaryTemplates + "/theme-default/includes-head.html",
		"theme-minimal": emissaryTemplates + "/theme-minimal/includes-head.html",
		"qwerty-theme":  "../../qwertylicious/qwerty-theme/includes-head.html",
	}

	for name, filename := range heads {
		t.Run(name, func(t *testing.T) {

			content, err := os.ReadFile(filename)

			if os.IsNotExist(err) {
				t.Skipf("%s is not checked out", filename)
			}

			require.NoError(t, err)

			if (name == "qwerty-theme") && !strings.Contains(string(content), "IsIndexable") {
				t.Skip("this qwertylicious checkout predates its noindex directive")
			}

			// Theme partials call other partials and helpers this test does not need, so only the
			// directive's own lines are executed
			head := template.Must(template.New(name).Parse(robotsLines(t, string(content))))

			render := func(indexable bool) string {
				var buffer strings.Builder
				require.NoError(t, head.Execute(&buffer, indexableDot{indexable: indexable}))
				return buffer.String()
			}

			require.Contains(t, render(false), `<meta name="robots" content="noindex">`)
			require.NotContains(t, render(true), `robots`)
		})
	}
}

// robotsLines returns the "if not .IsIndexable" block of an includes-head file
func robotsLines(t *testing.T, content string) string {

	start := strings.Index(content, "{{- if not .IsIndexable }}")
	require.GreaterOrEqual(t, start, 0, "includes-head has no IsIndexable block")

	end := strings.Index(content[start:], "{{- end }}")
	require.GreaterOrEqual(t, end, 0, "includes-head's IsIndexable block is not closed")

	return content[start : start+end+len("{{- end }}")]
}
