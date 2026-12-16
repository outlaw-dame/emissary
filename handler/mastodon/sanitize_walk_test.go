package mastodon

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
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

// walkEntry and walkForYou have the shape of homeEntry and forYouEntry: a lowercase type that embeds a toot
// Status, embedded in an entity with a reason.  json writes the Status fields flat in the outer object.
type walkEntry struct {
	object.Status
	Segment string `json:"segment"`
	hidden  string
}

type walkForYou struct {
	walkEntry
	Reason string `json:"reason"`
}

type walkForYouPointer struct {
	*walkEntry
	Reason string `json:"reason"`
}

// walkSkipped is embedded with a "-" tag, which json leaves out of the answer
type walkSkipped struct {
	walkEntry `json:"-"`
	Reason    string `json:"reason"`
}

// walkNested is embedded under a json name, so json writes it as an object of its own
type walkNested struct {
	walkEntry `json:"entry"`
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

// requireFlatClean encodes a value the way the serializer will and checks the hostile Status inside came out cleaned, at the top level
func requireFlatClean(t *testing.T, value any, wantReason string) {

	t.Helper()

	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/emissary/for_you", nil), recorder)
	require.NoError(t, JSONSerializer{}.Serialize(ctx, value, ""))
	requireClean(t, recorder.Body.String())

	decoded := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded))
	require.Equal(t, "<p>hi</p>x", decoded["content"], "the Status inside the embed is written flat and cleaned")
	require.Equal(t, "", decoded["url"])
	require.Equal(t, wantReason, decoded["reason"])
}

// The shape of the real forYouEntry: a lowercase embedded type that embeds a Status.  encoding/json writes its fields flat,
// so the walker has to go into it though the type name is not exported.
func TestSanitizeEntity_WalksUnexportedEmbeds(t *testing.T) {

	entry := walkForYou{walkEntry: walkEntry{Status: hostileStatus(), Segment: evilText}, Reason: evilText}

	t.Run("value", func(t *testing.T) {
		requireFlatClean(t, entry, "name")
		require.Equal(t, "name", sanitizeEntity(entry, "").(walkForYou).Segment)
	})

	t.Run("pointer to entry", func(t *testing.T) {
		requireFlatClean(t, &entry, "name")
	})

	t.Run("slice of entries", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/emissary/for_you", nil), recorder)
		require.NoError(t, JSONSerializer{}.Serialize(ctx, []walkForYou{entry, entry}, ""))
		requireClean(t, recorder.Body.String())
		require.Equal(t, 2, strings.Count(recorder.Body.String(), `"content":"\u003cp\u003ehi\u003c/p\u003ex"`))
	})

	t.Run("slice of pointers, with a nil", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/emissary/for_you", nil), recorder)
		require.NoError(t, JSONSerializer{}.Serialize(ctx, []*walkForYou{&entry, nil}, ""))
		requireClean(t, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "null")
	})

	t.Run("embedded pointer", func(t *testing.T) {
		pointer := walkForYouPointer{walkEntry: &walkEntry{Status: hostileStatus(), Segment: evilText}, Reason: evilText}
		requireFlatClean(t, pointer, "name")
		requireFlatClean(t, []walkForYouPointer{pointer}[0], "name")

		// A nil embedded pointer is left alone
		require.Nil(t, sanitizeEntity(walkForYouPointer{Reason: evilText}, "").(walkForYouPointer).walkEntry)
	})

	t.Run("map and interface holding an entry", func(t *testing.T) {
		body := encode(t, map[string]any{"entries": []any{entry}, "one": &entry})
		requireClean(t, body)
	})

	t.Run("embedded under a json name", func(t *testing.T) {
		nested := walkNested{walkEntry: walkEntry{Status: hostileStatus()}}
		requireClean(t, encode(t, nested))
		require.Equal(t, "<p>hi</p>x", sanitizeEntity(nested, "").(walkNested).Content)
	})

	t.Run("embedded with a dash tag is not written, so it is not walked", func(t *testing.T) {
		skipped := walkSkipped{walkEntry: walkEntry{Status: hostileStatus()}, Reason: evilText}
		result := sanitizeEntity(skipped, "").(walkSkipped)
		require.Equal(t, "name", result.Reason)
		require.Equal(t, evilHTML, result.Content, "left as it was: json never writes it")

		written, err := json.Marshal(result)
		require.NoError(t, err)
		require.JSONEq(t, `{"reason":"name"}`, string(written))
	})
}

func TestSanitizeEntity_UnexportedEmbedKeepsInputAndPrivateFields(t *testing.T) {

	entry := walkForYouPointer{walkEntry: &walkEntry{Status: hostileStatus(), Segment: evilText, hidden: evilText}, Reason: evilText}
	result := sanitizeEntity(entry, "").(walkForYouPointer)

	// The input, and the struct its embedded pointer points to, are not touched
	require.Equal(t, evilHTML, entry.Content)
	require.Equal(t, evilText, entry.Segment)
	require.NotSame(t, entry.walkEntry, result.walkEntry)

	// A private field is copied across and never written
	require.Equal(t, evilText, result.hidden)

	written, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(written), "hidden")
}

// Keys are text too: a map written to a client has them cleaned
func TestSanitizeEntity_CleansMapKeys(t *testing.T) {

	result := sanitizeEntity(map[string]string{evilText: "v"}, "").(map[string]string)
	require.Equal(t, map[string]string{"name": "v"}, result)

	counts := sanitizeEntity(map[string]int{evilText: 3}, "").(map[string]int)
	require.Equal(t, map[string]int{"name": 3}, counts)

	deep := sanitizeEntity(map[string]any{"a": map[string][]string{evilText: {evilText}}}, "").(map[string]any)
	require.Equal(t, map[string]any{"a": map[string][]string{"name": {"name"}}}, deep)

	// Types that cannot hold text are not copied
	numbers := map[int]int{1: 2}
	require.Equal(t, numbers, sanitizeEntity(numbers, ""))
}

// A json.RawMessage is bytes, and the walker does not read inside it.  That is safe only while no response holds
// remote text in one, so this fails the day one is added to a type that is written to a client.
func TestHandlers_CarryNoRawJSON(t *testing.T) {

	raw := reflect.TypeFor[json.RawMessage]()

	var holdsRaw func(kind reflect.Type, seen map[reflect.Type]bool) bool

	holdsRaw = func(kind reflect.Type, seen map[reflect.Type]bool) bool {

		if kind == raw {
			return true
		}

		if seen[kind] {
			return false
		}

		seen[kind] = true

		switch kind.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			return holdsRaw(kind.Elem(), seen)

		case reflect.Map:
			return holdsRaw(kind.Key(), seen) || holdsRaw(kind.Elem(), seen)

		case reflect.Struct:
			for index := range kind.NumField() {
				if holdsRaw(kind.Field(index).Type, seen) {
					return true
				}
			}
		}

		return false
	}

	for kind := range entityTypes {
		require.False(t, holdsRaw(kind, map[reflect.Type]bool{}), "%s holds a json.RawMessage, which the cleaner does not read", kind)
	}

	// The types declared in this package: any type that names RawMessage is a candidate for a response
	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)

	files := token.NewFileSet()

	for _, path := range paths {

		if strings.HasSuffix(path, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(files, path, nil, 0)
		require.NoError(t, err, path)

		ast.Inspect(file, func(node ast.Node) bool {

			if spec, ok := node.(*ast.TypeSpec); ok {
				ast.Inspect(spec.Type, func(inner ast.Node) bool {
					if selector, ok := inner.(*ast.SelectorExpr); ok && selector.Sel.Name == "RawMessage" {
						t.Errorf("%s: type %s holds a json.RawMessage, which the cleaner does not read", path, spec.Name.Name)
					}
					return true
				})
			}

			return true
		})
	}

	// The check itself works
	require.True(t, holdsRaw(reflect.TypeFor[struct{ Items []map[string]json.RawMessage }](), map[reflect.Type]bool{}))
}
