package mastodon

import (
	"reflect"
	"strings"
	"sync"

	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/toot/object"
)

// The Mastodon API writes more than toot's entities: Emissary's own (collections, starter packs, suggestions,
// the labelled home timeline) and plain maps for errors.  Listing each of those in a switch means the next one
// added is written to a client uncleaned until someone remembers.  So everything that is not a toot entity
// is walked by reflection instead: a copy is built, every string in it is cleaned, and every toot entity
// inside it (an Account in a suggestion, the Status embedded in a home entry) is handed to its own cleaner.
// Nothing needs to be registered, and a type from another branch is covered the moment it is merged.

// ownPackage is the import path of this package.  Only its types have fields named url and uri that
// hold a web address; toot's own types are cleaned by name above, and a field like Instance_V1's uri
// is a domain name.
var ownPackage = reflect.TypeFor[cleaner]().PkgPath()

// walkedTypes remembers, for each type, whether it holds anything that walk must clean
var walkedTypes sync.Map

// entityTypes are the toot types that clean sends to a cleaner of their own
var entityTypes = map[reflect.Type]bool{
	reflect.TypeFor[object.Status]():          true,
	reflect.TypeFor[object.Account]():         true,
	reflect.TypeFor[object.Notification]():    true,
	reflect.TypeFor[object.Conversation]():    true,
	reflect.TypeFor[object.Context]():         true,
	reflect.TypeFor[object.Search]():          true,
	reflect.TypeFor[object.Tag]():             true,
	reflect.TypeFor[object.PreviewCard]():     true,
	reflect.TypeFor[object.Translation]():     true,
	reflect.TypeFor[object.Poll]():            true,
	reflect.TypeFor[object.MediaAttachment](): true,
	reflect.TypeFor[object.StatusEdit]():      true,
	reflect.TypeFor[object.CustomEmoji]():     true,
}

// walkDepthLimit stops a runaway structure (a map decoded from deeply nested JSON, say).  Real entities nest a few levels (a status in a boost in a
// notification), so this is far above any answer and far below a stack overflow.
const walkDepthLimit = 64

// walk returns a cleaned copy of any value, or the value itself when it holds no string
func (c cleaner) walk(value any) any {

	if value == nil {
		return nil
	}

	original := reflect.ValueOf(value)

	if !needsWalk(original.Type()) {
		return value
	}

	return c.walkValue(original, false, 0).Interface()
}

// needsWalk is TRUE when a value of the type can hold a string, directly or through a pointer, slice,
// map, interface or struct field
func needsWalk(kind reflect.Type) bool {

	if cached, ok := walkedTypes.Load(kind); ok {
		return cached.(bool)
	}

	result := holdsText(kind, map[reflect.Type]bool{})

	// Only the type that was asked about is remembered.  A type met halfway through a cycle was judged
	// without the fields that were still being read, so its answer is not final.
	walkedTypes.Store(kind, result)
	return result
}

func holdsText(kind reflect.Type, seen map[reflect.Type]bool) bool {

	if entityTypes[kind] {
		return true
	}

	if seen[kind] {
		return false
	}

	seen[kind] = true

	switch kind.Kind() {

	case reflect.String, reflect.Interface:
		return true

	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return holdsText(kind.Elem(), seen)

	case reflect.Struct:
		for index := range kind.NumField() {
			if field := kind.Field(index); field.IsExported() && holdsText(field.Type, seen) {
				return true
			}
		}
	}

	return false
}

// isWebAddressField is TRUE for a field of one of this package's entities that holds a web address
func isWebAddressField(owner reflect.Type, field reflect.StructField) bool {

	if owner.PkgPath() != ownPackage {
		return false
	}

	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return name == "url" || name == "uri" || strings.HasSuffix(name, "_url") || strings.HasSuffix(name, "_uri")
}

// walkValue returns a cleaned copy of value.  webAddress is TRUE when the value sits in a field that
// holds web addresses, and passes down to the strings in a slice or pointer there.
func (c cleaner) walkValue(value reflect.Value, webAddress bool, depth int) reflect.Value {

	kind := value.Type()

	if !needsWalk(kind) {
		return value
	}

	// Past the limit the value is dropped, not passed along unchecked
	if depth > walkDepthLimit {
		return reflect.Zero(kind)
	}

	if entityTypes[kind] {
		return reflect.ValueOf(c.clean(value.Interface()))
	}

	switch kind.Kind() {

	case reflect.String:
		cleaned := cleanString(value.String(), webAddress)
		return reflect.ValueOf(cleaned).Convert(kind)

	case reflect.Pointer:
		if value.IsNil() {
			return value
		}

		inner := c.walkValue(value.Elem(), webAddress, depth+1)

		// A web address that was dropped is null, not an empty string
		if webAddress && kind.Elem().Kind() == reflect.String && inner.String() == "" {
			return reflect.Zero(kind)
		}

		result := reflect.New(kind.Elem())
		result.Elem().Set(inner)
		return result

	case reflect.Interface:
		if value.IsNil() {
			return value
		}

		result := reflect.New(kind).Elem()
		result.Set(c.walkValue(value.Elem(), webAddress, depth+1))
		return result

	case reflect.Slice:
		if value.IsNil() {
			return value
		}

		result := reflect.MakeSlice(kind, value.Len(), value.Len())

		for index := range value.Len() {
			result.Index(index).Set(c.walkValue(value.Index(index), webAddress, depth+1))
		}

		return result

	case reflect.Array:
		result := reflect.New(kind).Elem()

		for index := range value.Len() {
			result.Index(index).Set(c.walkValue(value.Index(index), webAddress, depth+1))
		}

		return result

	case reflect.Map:
		if value.IsNil() {
			return value
		}

		result := reflect.MakeMapWithSize(kind, value.Len())
		entries := value.MapRange()

		for entries.Next() {
			result.SetMapIndex(entries.Key(), c.walkValue(entries.Value(), false, depth+1))
		}

		return result

	case reflect.Struct:
		result := reflect.New(kind).Elem()
		result.Set(value)

		for index := range kind.NumField() {

			field := kind.Field(index)

			// Unexported fields are not written to JSON, and cannot be set
			if !field.IsExported() || !needsWalk(field.Type) {
				continue
			}

			result.Field(index).Set(c.walkValue(value.Field(index), isWebAddressField(kind, field), depth+1))
		}

		return result
	}

	return value
}

// cleanString cleans one string found by walk
func cleanString(value string, webAddress bool) string {

	if webAddress {
		return convert.MastodonURL(value)
	}

	return convert.MastodonString(value)
}
