package step

import (
	"text/template"

	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
)

// SetBookmark is a Step that saves or removes the signed-in User's private bookmark ("save for later")
// on a post, identified by its URL.  It changes nothing on GET.
type SetBookmark struct {
	URL   *template.Template // the post to bookmark (default: the "url" query parameter)
	Value *template.Template // "true" saves the bookmark, "false" removes it (default: the "value" query parameter)
}

// NewSetBookmark returns a fully initialized SetBookmark object
func NewSetBookmark(stepInfo mapof.Any, funcMap template.FuncMap) (SetBookmark, error) {

	const location = "model.step.NewSetBookmark"

	url, err := template.New("").Funcs(funcMap).Parse(first(stepInfo.GetString("url"), "{{.QueryParam `url`}}"))

	if err != nil {
		return SetBookmark{}, derp.Wrap(err, location, "Parsing url template")
	}

	value, err := template.New("").Funcs(funcMap).Parse(first(stepInfo.GetString("value"), "{{.QueryParam `value`}}"))

	if err != nil {
		return SetBookmark{}, derp.Wrap(err, location, "Parsing value template")
	}

	return SetBookmark{URL: url, Value: value}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step SetBookmark) Name() string {
	return "set-bookmark"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step SetBookmark) RequiredModel() string {
	return ""
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step SetBookmark) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step SetBookmark) RequiredRoles() []string {
	return []string{}
}
