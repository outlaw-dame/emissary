package asnormalizer

import (
	"strings"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/convert"
)

// Consent signals an actor or object may publish, kept so that readers above the cache can honour them.
// The names are repeated from model (tools packages may not import model's constants for this), and a
// test pins them together.
const (
	propertySearchableBy = "searchableBy" // FEP-268d: who may find it in search
	propertyXRobotsTag   = "xRobotsTag"   // FEP-5e53: an X-Robots-Tag value
	propertySPC          = "SPC"          // FEP-5e53: the author's Global Privacy Control
	propertySecGPC       = "secGPC"       // An alternate spelling of SPC that some implementations write
)

// searchableByMaxValues bounds how many searchableBy ids are kept
const searchableByMaxValues = 16

// xRobotsTagMaxLength bounds the xRobotsTag value that is kept
const xRobotsTagMaxLength = 256

// applyConsentSignals copies an actor's or object's consent signals into the normalized document:
//
//   - searchableBy as a list of at most 16 id strings, left out when it holds none.  JSON-LD reads an
//     empty list as no value at all (FEP-268d), and a signature does not cover one, so `[]` is absent.
//   - xRobotsTag as a string (a list of strings is joined with ", "), left out when it is empty.
//   - SPC (or secGPC) as TRUE, only when the document sends a truthy value; FALSE is the same as absent.
//
// Only strings and embedded objects' ids are read, so nothing is loaded.
func applyConsentSignals(document streams.Document, result map[string]any) {

	if searchableBy := idList(document.Get(propertySearchableBy), searchableByMaxValues); len(searchableBy) > 0 {
		result[propertySearchableBy] = searchableBy
	}

	if xRobotsTag := robotsValue(document.Get(propertyXRobotsTag)); xRobotsTag != "" {
		result[propertyXRobotsTag] = xRobotsTag
	}

	documentMap := document.Map()

	for _, property := range []string{propertySPC, propertySecGPC} {
		if value, exists := documentMap[property]; exists && isTruthy(value) {
			result[propertySPC] = true
			break
		}
	}
}

// idList returns the ids in a value that may be one id, one embedded object, or a list of either, at most
// `maximum` of them, without repeats.  An id is read with ID(), which returns a string as itself and never
// loads it.
func idList(value streams.Document, maximum int) []string {

	result := make([]string, 0)

	for item := range value.Range() {

		id := item.ID()

		if (id == "") || containsString(result, id) {
			continue
		}

		result = append(result, id)

		if len(result) == maximum {
			break
		}
	}

	return result
}

// robotsValue returns an xRobotsTag value as one string, joining a list with ", ", bounded in length
func robotsValue(value streams.Document) string {

	values := make([]string, 0)
	length := 0

	for item := range value.Range() {

		// Stop once the bound is reached, so a long remote list is not joined whole
		if length > xRobotsTagMaxLength {
			break
		}

		if item.IsString() {
			if text := strings.TrimSpace(item.String()); text != "" {
				values = append(values, text)
				length += len(text) + 2
			}
		}
	}

	result := strings.Join(values, ", ")

	if len(result) > xRobotsTagMaxLength {
		result = result[:xRobotsTagMaxLength]
	}

	// Never keep half of a character, or invalid UTF-8 from the remote server
	return strings.ToValidUTF8(result, "")
}

// isTruthy reads SPC the way FEP-5e53 writes it (1), and also TRUE and "1"
func isTruthy(value any) bool {

	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return (typed == "1") || strings.EqualFold(typed, "true")
	case bool:
		return typed
	default:
		return convert.Int(value) == 1
	}
}

// containsString reports whether a slice holds a value
func containsString(values []string, value string) bool {

	for _, item := range values {
		if item == value {
			return true
		}
	}

	return false
}
