package mastodon

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// forYouShaped looks like the entities other branches add: a toot Status flat-embedded in a struct with
// extra fields of its own.  Nothing here is registered with the cleaner.
type forYouShaped struct {
	object.Status
	Reason  string           `json:"reason"`
	Link    *string          `json:"url"`
	Related []object.Account `json:"related"`
	Extra   map[string]any   `json:"extra"`
	Tags    []string         `json:"topics"`
}

type walkNode struct {
	Name     string      `json:"name"`
	Children []*walkNode `json:"children"`
}

func ptr[T any](value T) *T {
	return &value
}

// Any struct, slice, map, pointer or interface that reaches the writer is cleaned, without being named in the cleaner
func TestSanitizeEntity_WalksUnlistedTypes(t *testing.T) {

	status := hostileStatus()

	value := map[string]any{
		"entry": forYouShaped{
			Status:  status,
			Reason:  evilText,
			Link:    ptr(evilURL),
			Related: []object.Account{hostileAccount()},
			Extra:   map[string]any{"deep": []any{evilText, map[string]string{"x": evilText}}},
			Tags:    []string{evilText},
		},
		"entries": []*forYouShaped{{Status: status, Reason: evilText}, nil},
		"text":    evilText,
	}

	result := sanitizeEntity(value, "").(map[string]any)
	body := encode(t, result)
	requireClean(t, body)

	entry := result["entry"].(forYouShaped)
	require.Equal(t, "name", entry.Reason)
	require.Equal(t, "<p>hi</p>x", entry.Content, "the embedded Status goes through its own cleaner")
	require.Equal(t, "name", entry.Tags[0])
	require.Equal(t, "name", result["text"])
	require.Nil(t, result["entries"].([]*forYouShaped)[1])

	// A field named url in one of this package's types is checked as a web address, and a dropped one is null
	require.Nil(t, entry.Link)
}

// The fields named url or uri in Emissary's own entities are web addresses, and a dropped one is null when the field can be
func TestSanitizeEntity_WalksWebAddresses(t *testing.T) {

	collection := collectionEntity{URI: evilURL, URL: ptr(evilURL), Name: evilText, Description: ptr(evilText)}
	cleaned := sanitizeEntity(collectionsEntity{Collections: []collectionEntity{collection}}, "").(collectionsEntity).Collections[0]

	require.Equal(t, "", cleaned.URI)
	require.Nil(t, cleaned.URL)
	require.Equal(t, "name", cleaned.Name)
	require.Equal(t, "name", *cleaned.Description)

	good := collectionEntity{URI: "https://example.com/c/1", URL: ptr("https://example.com/@a")}
	cleaned = sanitizeEntity(good, "").(collectionEntity)
	require.Equal(t, good, cleaned)

	pack := sanitizeEntity(starterPackEntity{
		URI: "http:foo", URL: "https://user:pw@example.com/", Source: evilText, Topics: []string{evilText},
		Attribution: &starterPackCredit{Name: evilText, URL: evilURL},
	}, "").(starterPackEntity)

	require.Equal(t, "", pack.URI)
	require.Equal(t, "", pack.URL)
	require.Equal(t, "name", pack.Source)
	require.Equal(t, []string{"name"}, pack.Topics)
	require.Equal(t, "name", pack.Attribution.Name)
	require.Equal(t, "", pack.Attribution.URL)

	credit := sanitizeEntity(creditEntity{URL: evilURL, LicenseURL: evilURL, Note: evilText}, "").(creditEntity)
	require.Equal(t, "", credit.URL)
	require.Equal(t, "", credit.LicenseURL)
	require.Equal(t, "name", credit.Note)
}

// toot's own types hold names like uri that are not web addresses, and must be left whole
func TestSanitizeEntity_LeavesTootFieldsWhole(t *testing.T) {

	instance := object.Instance_V1{URI: "example.com", Title: "My server"}
	require.Equal(t, instance, sanitizeEntity(instance, ""))

	application := object.Application{Name: "app", RedirectURI: "urn:ietf:wg:oauth:2.0:oob"}
	require.Equal(t, application, sanitizeEntity(application, ""))
}

func TestSanitizeEntity_WalkDoesNotChangeItsInput(t *testing.T) {

	input := map[string]any{"list": []string{evilText}, "entry": forYouShaped{Reason: evilText, Tags: []string{evilText}}}
	_ = sanitizeEntity(input, "")

	require.Equal(t, evilText, input["list"].([]string)[0])
	require.Equal(t, evilText, input["entry"].(forYouShaped).Reason)
	require.Equal(t, evilText, input["entry"].(forYouShaped).Tags[0])
}

func TestSanitizeEntity_WalkKeepsShapes(t *testing.T) {

	// Nil stays nil (so null and [] are written as they were), empty stays empty, numbers and times are untouched
	type shape struct {
		Nil     []string          `json:"nil"`
		Empty   []string          `json:"empty"`
		Map     map[string]string `json:"map"`
		Number  int               `json:"number"`
		Boolean bool              `json:"boolean"`
		Pointer *string           `json:"pointer"`
	}

	result := sanitizeEntity(shape{Empty: []string{}, Number: 5, Boolean: true}, "").(shape)
	require.Nil(t, result.Nil)
	require.NotNil(t, result.Empty)
	require.Nil(t, result.Map)
	require.Nil(t, result.Pointer)
	require.Equal(t, 5, result.Number)
	require.True(t, result.Boolean)

	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.JSONEq(t, `{"nil":null,"empty":[],"map":null,"number":5,"boolean":true,"pointer":null}`, string(encoded))
}

// A structure nested without bound is cut off, never passed along uncleaned
func TestSanitizeEntity_WalkLimitsDepth(t *testing.T) {

	root := &walkNode{Name: evilText}
	node := root

	for range 200 {
		next := &walkNode{Name: evilText}
		node.Children = []*walkNode{next}
		node = next
	}

	result := sanitizeEntity(root, "").(*walkNode)
	require.Equal(t, "name", result.Name)

	depth := 0

	for node := result; node != nil && len(node.Children) > 0; node = node.Children[0] {
		require.Equal(t, "name", node.Name)
		depth++
	}

	require.Less(t, depth, 200)
	require.Greater(t, depth, 10)
}

// Through the serializer, an Emissary entity with no cleaner of its own comes out clean
func TestJSONSerializer_CleansUnlistedTypes(t *testing.T) {

	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/emissary/for_you", nil), recorder)
	ctx.SetPath("/api/v1/emissary/for_you")

	require.NoError(t, JSONSerializer{}.Serialize(ctx, []forYouShaped{{Status: hostileStatus(), Reason: evilText}}, ""))
	requireClean(t, recorder.Body.String())
}

// bypassingWrites are the calls that write a response without going through echo's serializer, which is where text is cleaned
var bypassingWrites = map[string]bool{
	"JSONBlob": true, "JSONPBlob": true, "Blob": true, "Stream": true, "String": true, "HTMLBlob": true, "XML": true, "XMLBlob": true,
}

// allowedBypass lists the places that write a body without the serializer, and why that is safe
var allowedBypass = map[string]string{
	"json.go":      "the serializer itself",
	"streaming.go": "the streaming API writes through marshalJSON, which cleans",
}

// A route that writes its answer by any means other than ctx.JSON would skip the cleaner.  This reads the source for such calls.
func TestHandlers_WriteOnlyThroughTheCleaningWriter(t *testing.T) {

	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)

	files := token.NewFileSet()
	found := []string{}

	for _, path := range paths {

		if strings.HasSuffix(path, "_test.go") || allowedBypass[path] != "" {
			continue
		}

		file, err := parser.ParseFile(files, path, nil, 0)
		require.NoError(t, err, path)

		ast.Inspect(file, func(node ast.Node) bool {

			call, ok := node.(*ast.CallExpr)

			if !ok {
				return true
			}

			selector, ok := call.Fun.(*ast.SelectorExpr)

			if !ok {
				return true
			}

			switch {
			case bypassingWrites[selector.Sel.Name]:
				if receiver, ok := selector.X.(*ast.Ident); ok && receiver.Name == "ctx" {
					found = append(found, path+": ctx."+selector.Sel.Name)
				}

			case selector.Sel.Name == "NewEncoder":
				found = append(found, path+": json.NewEncoder")

			case selector.Sel.Name == "Write":
				if inner, ok := selector.X.(*ast.CallExpr); ok {
					if response, ok := inner.Fun.(*ast.SelectorExpr); ok && response.Sel.Name == "Response" {
						found = append(found, path+": ctx.Response().Write")
					}
				}
			}

			return true
		})
	}

	require.Empty(t, found, "these write an answer without the serializer that cleans it: use ctx.JSON, or add the file to allowedBypass with the reason")
}
