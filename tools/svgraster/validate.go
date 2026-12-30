package svgraster

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Limits that bound what the validator and the renderer will accept.
const (
	MaxBytes      = 1 << 20 // Largest SVG document accepted (1 MiB)
	maxElements   = 2500    // Most elements in one document
	maxUses       = 16      // Most <use> elements; each can expand into a whole subtree
	maxDepth      = 32      // Deepest element nesting
	maxAttributes = 64      // Most attributes on one element
)

// ErrRejected marks an SVG that is refused because of what it contains or how big it is.
// Anything else that goes wrong (a busy renderer, a spent time budget) is not this error.
var ErrRejected = errors.New("svg rejected")

func rejected(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRejected, fmt.Sprintf(format, args...))
}

// blockedElements can run code, embed another document, or load a resource, so a file that
// contains one is refused outright, even though the renderer would ignore it.
var blockedElements = map[string]bool{
	"script":        true,
	"foreignobject": true,
	"iframe":        true,
	"object":        true,
	"embed":         true,
	"handler":       true,
	"listener":      true,
	"audio":         true,
	"video":         true,
	"canvas":        true,
}

// animatedElements may rewrite another element's attributes while the document plays.
var animatedElements = map[string]bool{
	"set":     true,
	"animate": true,
}

// validate walks every token of an SVG document and refuses anything outside a narrow allowance.
// It uses Go's streaming XML decoder, which never reads a DTD, resolves an entity, or fetches a
// URL, and it refuses the document type declarations that could ask it to.
func validate(data []byte) error {

	if len(data) > MaxBytes {
		return rejected("document is larger than %d bytes", MaxBytes)
	}

	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	decoder.CharsetReader = nil // UTF-8 only; any other declared encoding is an error

	var (
		elements int
		depth    int
		sawRoot  bool
		inStyle  int
		uses     int
	)

	for {
		token, err := decoder.Token()

		if err == io.EOF {
			break
		}

		if err != nil {
			return rejected("not well-formed XML")
		}

		switch t := token.(type) {

		case xml.StartElement:
			elements++
			depth++

			if elements > maxElements {
				return rejected("more than %d elements", maxElements)
			}

			if depth > maxDepth {
				return rejected("nested deeper than %d elements", maxDepth)
			}

			name := strings.ToLower(t.Name.Local)

			if !sawRoot {
				sawRoot = true

				if name != "svg" {
					return rejected("root element is not <svg>")
				}
			}

			if blockedElements[name] {
				return rejected("<%s> is not allowed", name)
			}

			if name == "use" {
				uses++

				if uses > maxUses {
					return rejected("more than %d <use> elements", maxUses)
				}
			}

			if name == "style" {
				inStyle++
			}

			if len(t.Attr) > maxAttributes {
				return rejected("more than %d attributes on one element", maxAttributes)
			}

			if err := validateAttributes(name, t.Attr); err != nil {
				return err
			}

		case xml.EndElement:
			depth--

			if strings.EqualFold(t.Name.Local, "style") {
				inStyle--
			}

		case xml.CharData:
			if inStyle > 0 {
				if err := validateStyle(string(t)); err != nil {
					return err
				}
			}

		case xml.ProcInst:
			// RULE: only the XML declaration.  A stylesheet instruction loads an external document.
			if t.Target != "xml" {
				return rejected("processing instruction <?%s?> is not allowed", t.Target)
			}

		case xml.Directive:
			if err := validateDirective(t); err != nil {
				return err
			}
		}
	}

	if !sawRoot {
		return rejected("no <svg> element")
	}

	return nil
}

// validateDirective allows only a plain DOCTYPE with no internal subset.  Entities can only be
// declared in a subset, so refusing "[" refuses every entity-expansion attack.
func validateDirective(directive xml.Directive) error {

	text := strings.ToLower(string(directive))

	if !strings.HasPrefix(text, "doctype") {
		return rejected("directive is not allowed")
	}

	if strings.ContainsAny(text, "[]") || strings.Contains(text, "entity") {
		return rejected("DOCTYPE may not declare entities")
	}

	return nil
}

// validateAttributes refuses event handlers, external references, and style values that load things.
func validateAttributes(element string, attributes []xml.Attr) error {

	for _, attribute := range attributes {

		name := strings.ToLower(attribute.Name.Local)
		value := attribute.Value

		// Event handler attributes (onload, onclick, ...)
		if strings.HasPrefix(name, "on") {
			return rejected("event attribute %q is not allowed", name)
		}

		// A scripted or animated reference could point somewhere else after load
		if animatedElements[element] && ((name == "attributename") && strings.Contains(strings.ToLower(value), "href")) {
			return rejected("<%s> may not set an href", element)
		}

		if name == "href" {
			if err := validateReference(value); err != nil {
				return err
			}

			continue
		}

		if err := validateStyle(value); err != nil {
			return err
		}
	}

	return nil
}

// validateReference allows a link to an element in this document, or an embedded raster image.
func validateReference(value string) error {

	value = cleanValue(value)

	if strings.HasPrefix(value, "#") {
		return nil
	}

	for _, prefix := range []string{"data:image/png;base64,", "data:image/jpeg;base64,", "data:image/gif;base64,", "data:image/webp;base64,"} {
		if strings.HasPrefix(value, prefix) {
			return nil
		}
	}

	return rejected("reference to anything outside the document is not allowed")
}

// validateStyle refuses CSS and presentation values that fetch a resource or hide what they do.
// A url() may only point at an element in the same document.
func validateStyle(value string) error {

	value = cleanValue(value)

	if strings.Contains(value, "@import") || strings.Contains(value, "expression(") || strings.Contains(value, "javascript:") || strings.Contains(value, "vbscript:") {
		return rejected("style value loads an outside resource")
	}

	if strings.Contains(value, "image-set(") || strings.Contains(value, "src(") {
		return rejected("style value loads an outside resource")
	}

	// RULE: CSS escapes (\75rl) can spell a keyword the checks below look for
	if strings.Contains(value, `\`) {
		return rejected("escape sequences are not allowed in style values")
	}

	remaining := value

	for {
		index := strings.Index(remaining, "url(")

		if index < 0 {
			return nil
		}

		remaining = remaining[index+len("url("):]

		if !strings.HasPrefix(remaining, "#") {
			return rejected("url() may only refer to an element in the same document")
		}
	}
}

// cleanValue lower-cases a value and strips whitespace, control characters, and quotes, so
// "jav\tascript:" and "url( 'http://...' )" cannot hide from a prefix check.
func cleanValue(value string) string {

	return strings.Map(func(r rune) rune {
		switch {
		case r <= ' ', r == 0x7f, r == '\'', r == '"':
			return -1
		}
		return r
	}, strings.ToLower(value))
}
