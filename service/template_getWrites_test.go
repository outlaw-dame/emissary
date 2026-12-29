package service

import (
	"sort"
	"testing"

	"github.com/EmissarySocial/emissary/model/step"
	"github.com/stretchr/testify/require"
)

// TestEmbeddedTemplates_NoSaveOnGet fails when any action shipped in _embed/templates saves during a GET.
//
// A GET has to be safe to repeat and safe to trigger from somewhere else: mail scanners, link
// previews, prefetchers, and a cross-site <img> all send GETs the user never chose to make, and
// CrossOriginProtection only guards the other methods.  base-outbox's follower-confirm used to run
// `save` with method "get", so merely opening the link in the confirmation email activated the
// subscription.  It now shows a page and saves on the POST that the page's button sends.
//
// A new GET write has to be added to getWritesAllowed with the reason it cannot be a POST.
func TestEmbeddedTemplates_NoSaveOnGet(t *testing.T) {

	templateService := loadEmbeddedTemplates(t)
	found := make([]string, 0)

	for templateID, template := range templateService.templatePrep {
		for actionID, action := range template.Actions {
			for _, problem := range stepsThatWriteOnGet(action.Steps) {
				found = append(found, templateID+"/"+actionID+": "+problem)
			}
		}
	}

	sort.Strings(found)
	require.Equal(t, getWritesAllowed, found,
		"an action writes during a GET.  Move the write to the POST, or list it in getWritesAllowed with a reason")
}

// getWritesAllowed names every shipped action that writes on a GET, with the reason it must.
// It is empty on purpose.
var getWritesAllowed = []string{}

// stepsThatWriteOnGet returns a description of every step in the pipeline (and the pipelines
// nested inside it) that persists data when the request is a GET.  Save is the only step whose
// `method` option can turn a write on for GET: delete's GET only draws its confirm prompt.
func stepsThatWriteOnGet(steps []step.Step) []string {

	result := make([]string, 0)

	for _, current := range steps {

		switch typed := current.(type) {

		case step.Save:
			if typed.Method == "get" || typed.Method == "both" {
				result = append(result, "save with method "+typed.Method)
			}
		}

		for _, nested := range step.Nested(current) {
			result = append(result, stepsThatWriteOnGet(nested)...)
		}
	}

	return result
}
