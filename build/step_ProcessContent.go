package build

import (
	"io"
	"strings"
	"text/template"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/convert"
	"github.com/benpate/rosetta/html"
)

// StepProcessContent is an action step that reformats a Stream's content (format conversion, HTML
// removal, link detection).  The AddTags and TagPath fields are DEPRECATED and ignored: #hashtags
// are now extracted and linkified automatically in Stream.Save.  The fields remain so this struct
// stays convertible from model.step.ProcessContent.
type StepProcessContent struct {
	Format     string
	HardWraps  *template.Template // When it executes to "true", every line break in MARKDOWN content becomes a <br>
	RemoveHTML bool
	AddLinks   bool
	AddTags    bool   // Deprecated: #hashtags are processed automatically in Stream.Save
	TagPath    string // Deprecated: #hashtags are processed automatically in Stream.Save
}

// Get builds the HTML for this step - either a modal template selector, or the embedded edit form
func (step StepProcessContent) Get(builder Builder, buffer io.Writer) PipelineBehavior {
	return nil
}

// Post applies this step during a POST request. Implements the Step interface.
func (step StepProcessContent) Post(builder Builder, buffer io.Writer) PipelineBehavior {

	const location = "build.StepProcessContent.Post"

	// Require that we are working with a Stream object
	streamBuilder, ok := builder.(Stream)

	if !ok {
		return Halt().WithError(derp.Internal(location, "step: AddTags can only be used on a Stream"))
	}

	factory := streamBuilder.factory()
	contentService := factory.Content()

	stream := streamBuilder._stream

	hardWraps := step.useHardWraps(builder)

	// RULE: The body below the paywall gets exactly the same processing as the preview above it
	process := func(content *model.Content) {

		switch {

		case step.Format == "":
			// An empty format leaves the content as it is

		case hardWraps:
			*content = contentService.NewHardWraps(content.Raw)

		default:
			*content = contentService.New(step.Format, content.Raw)
		}

		if step.RemoveHTML {
			content.HTML = html.RemoveAnchors(content.HTML)
		}

		if step.AddLinks {
			contentService.ApplyLinks(content)
		}
	}

	process(&stream.Content)

	if stream.ContentRestricted.Raw != "" {
		process(&stream.ContentRestricted)
	}

	// NOTE: AddTags/TagPath are intentionally ignored here. #hashtags are extracted and linkified
	// automatically in Stream.Save (driven by the Template's tagPaths / tagUrl).

	return Continue()
}

// useHardWraps returns TRUE if this step renders MARKDOWN content with every line break as a <br>.
// Anything but "true" from the template is FALSE, so a missing value keeps standard Markdown.
func (step StepProcessContent) useHardWraps(data any) bool {

	if step.Format != model.ContentFormatMarkdown {
		return false
	}

	if step.HardWraps == nil {
		return false
	}

	return convert.Bool(strings.TrimSpace(executeTemplate(step.HardWraps, data)))
}
