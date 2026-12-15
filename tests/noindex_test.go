package tests

import (
	"html/template"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// robotsDot stands in for a page builder: includes-head reads only RobotsDirectives (and, in a theme
// written before the AI-use signals, IsIndexable)
type robotsDot struct {
	directives string
}

func (dot robotsDot) RobotsDirectives() string {
	return dot.directives
}

func (dot robotsDot) IsIndexable() bool {
	return !strings.Contains(dot.directives, "noindex")
}

// robotsBlocks are the two forms a theme's robots directive takes: the current one, which writes whatever
// the builder's RobotsDirectives returns (noindex and the AI-use signals), and the older one, which wrote
// only noindex from IsIndexable
var robotsBlocks = []string{"{{- with .RobotsDirectives }}", "{{- if not .IsIndexable }}"}

// TestIncludesHead_NoIndex renders every theme's includes-head against a page that may not be indexed
// (a profile whose owner turned off isIndexable, or a Stream whose author did), one whose author refuses AI
// training, and one that refuses nothing.  The builders decide the directives (build.Outbox, build.Stream,
// build.Theme); this checks that each theme's head writes them as the robots meta tag.  A sibling package
// that is not checked out is skipped, and so is a qwertylicious checkout from before its head wrote any
// directive (outlaw-dame/qwertylicious, branch qwerty/search-consent).  A qwertylicious checkout from before
// the AI-use signals (branch qwerty/consent-signals) is held to noindex alone.
func TestIncludesHead_NoIndex(t *testing.T) {

	heads := map[string]string{
		"theme-default": emissaryTemplates + "/theme-default/includes-head.html",
		"theme-minimal": emissaryTemplates + "/theme-minimal/includes-head.html",
		"qwerty-theme":  siblingPath("qwertylicious", "qwerty-theme", "includes-head.html"),
	}

	for name, filename := range heads {
		t.Run(name, func(t *testing.T) {

			content, err := os.ReadFile(filename)

			if os.IsNotExist(err) {
				skipMissingSibling(t, filename)
			}

			require.NoError(t, err)

			if (name == "qwerty-theme") && !strings.Contains(string(content), "IsIndexable") && !strings.Contains(string(content), "RobotsDirectives") {
				t.Skip("this qwertylicious checkout predates its noindex directive")
			}

			// Theme partials call other partials and helpers this test does not need, so only the
			// directive's own lines are executed
			block, current := robotsLines(t, name, string(content))
			head := template.Must(template.New(name).Parse(block))

			render := func(directives string) string {
				var buffer strings.Builder
				require.NoError(t, head.Execute(&buffer, robotsDot{directives: directives}))
				return buffer.String()
			}

			require.Contains(t, render("noindex"), `<meta name="robots" content="noindex">`)
			require.NotContains(t, render(""), `robots`)

			if !current {
				return
			}

			require.Contains(t, render("noindex, noai, noimageai"), `<meta name="robots" content="noindex, noai, noimageai">`)
			require.Contains(t, render("noai, noimageai"), `<meta name="robots" content="noai, noimageai">`)
		})
	}
}

// robotsLines returns the robots block of an includes-head file, and whether it is the current form.  Only
// qwertylicious may still hold the older form; Emissary's own themes must hold the current one.
func robotsLines(t *testing.T, name string, content string) (string, bool) {

	for index, opening := range robotsBlocks {

		start := strings.Index(content, opening)

		if start < 0 {
			continue
		}

		if index > 0 {
			require.Equal(t, "qwerty-theme", name, "Emissary's own themes write RobotsDirectives, not IsIndexable")
		}

		end := strings.Index(content[start:], "{{- end }}")
		require.GreaterOrEqual(t, end, 0, "includes-head's robots block is not closed")

		return content[start : start+end+len("{{- end }}")], (index == 0)
	}

	require.Fail(t, "includes-head has no robots block")
	return "", false
}
