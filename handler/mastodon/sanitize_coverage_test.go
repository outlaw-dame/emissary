package mastodon

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
)

// sanitizedReturnTypes are the Mastodon entities that handlers return and that can carry text from
// another server.  sanitizeEntity must clean every one of them.  Each is filled with a hostile
// value, so a type that falls out of the switch fails TestSanitizeEntity_ReturnTypesAreCovered.
var sanitizedReturnTypes = map[string]any{
	"Account":      object.Account{DisplayName: evilText, Note: evilHTML, URL: evilURL},
	"Context":      object.Context{Ancestors: []object.Status{{Content: evilHTML}}},
	"Conversation": object.Conversation{LastStatus: object.Status{Content: evilHTML}},
	"MediaAttachment": object.MediaAttachment{
		Description: evilText, URL: evilURL,
	},
	"Notification": object.Notification{Status: &object.Status{Content: evilHTML}},
	"PreviewCard":  object.PreviewCard{Title: evilText, HTML: evilHTML, URL: evilURL},
	"Search":       object.Search{Statuses: []object.Status{{Content: evilHTML}}},
	"Status":       object.Status{Content: evilHTML},
	"StatusEdit":   object.StatusEdit{Content: evilHTML},
	"Tag":          object.Tag{Name: evilText, URL: evilURL},
	"Translation":  object.Translation{Content: evilHTML},
}

// reviewedReturnTypes are returned by handlers but carry nothing from another server: they hold
// this server's own settings, the caller's own data, numbers, or the route always answers with an
// empty value.  A new return type must be added to one of the two lists after someone decides which.
var reviewedReturnTypes = map[string]string{
	"Announcement":              "always empty",
	"Application":               "the caller's own app registration",
	"CustomEmoji":               "always empty",
	"DomainBlock":               "this server's own block list",
	"ExtendedDescription":       "this server's own about page",
	"FamiliarFollowers":         "always empty",
	"FeaturedTag":               "the caller's own tags",
	"Filter":                    "the caller's own filters",
	"FilterKeyword":             "the caller's own filters",
	"FilterStatus":              "the caller's own filters",
	"Instance":                  "this server's own settings",
	"Instance_V1":               "this server's own settings",
	"List":                      "the caller's own lists",
	"Marker":                    "the caller's own read position",
	"NotificationPolicy":        "the caller's own settings and counts",
	"NotificationRequest":       "always empty",
	"NotificationsUnreadCount":  "a number",
	"Preferences":               "the caller's own settings",
	"Relationship":              "flags only",
	"Report":                    "always an error",
	"Rule":                      "this server's own rules",
	"ScheduledStatus":           "always empty",
	"StatusSource":              "the caller's own post, as plain text",
	"Token":                     "the caller's own token",
	"WebPushSubscription":       "the caller's own subscription",
	"WebPushSubscriptionAlerts": "the caller's own subscription",
}

// takesTransaction is TRUE for a function with a parameter of a toot txn type
func takesTransaction(signature *ast.FuncType) bool {

	found := false

	for _, param := range signature.Params.List {
		ast.Inspect(param.Type, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "txn" {
					found = true
				}
			}
			return !found
		})
	}

	return found
}

// returnedEntityNames lists the toot entity types that handler functions in this package return,
// read from the source so a route added later is noticed
func returnedEntityNames(t *testing.T) map[string]bool {

	t.Helper()

	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)

	files := token.NewFileSet()
	names := map[string]bool{}

	for _, path := range paths {

		if strings.HasSuffix(path, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(files, path, nil, 0)
		require.NoError(t, err, path)

		ast.Inspect(file, func(node ast.Node) bool {

			signature, ok := node.(*ast.FuncType)

			// Only the functions that answer a request, which take a toot transaction
			if !ok || signature.Results == nil || !takesTransaction(signature) {
				return true
			}

			for _, result := range signature.Results.List {
				ast.Inspect(result.Type, func(inner ast.Node) bool {
					if selector, ok := inner.(*ast.SelectorExpr); ok {
						if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "object" {
							names[selector.Sel.Name] = true
						}
					}
					return true
				})
			}

			return true
		})
	}

	return names
}

// TestSanitizeEntity_ReturnTypesAreCovered fails when a handler starts returning an entity that is
// neither cleaned by sanitizeEntity nor reviewed as holding no remote text
func TestSanitizeEntity_ReturnTypesAreCovered(t *testing.T) {

	missing := []string{}

	for name := range returnedEntityNames(t) {

		if _, cleaned := sanitizedReturnTypes[name]; cleaned {
			continue
		}

		if _, reviewed := reviewedReturnTypes[name]; !reviewed {
			missing = append(missing, name)
		}
	}

	sort.Strings(missing)
	require.Empty(t, missing, "handlers return these object types: add each to sanitizeEntity (and sanitizedReturnTypes), or to reviewedReturnTypes with the reason it holds no remote text")
}

// TestSanitizeEntity_CleansEveryListedType proves sanitizeEntity really cleans each type in sanitizedReturnTypes, alone and in a list
func TestSanitizeEntity_CleansEveryListedType(t *testing.T) {

	for name, hostile := range sanitizedReturnTypes {
		t.Run(name, func(t *testing.T) {

			encoded, err := json.Marshal(sanitizeEntity(hostile, ""))
			require.NoError(t, err)
			requireClean(t, strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(encoded)))
		})
	}

	// A list of cards is what a trends route would return
	cards := sanitizeEntity([]object.PreviewCard{{Title: evilText, HTML: evilHTML, URL: evilURL}}, "")
	encoded, err := json.Marshal(cards)
	require.NoError(t, err)
	requireClean(t, strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(encoded)))
}
