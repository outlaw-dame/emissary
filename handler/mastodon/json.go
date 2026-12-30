package mastodon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/labstack/echo/v4"
)

// A poll option's count that the viewer may not see is Mastodon's `"votes_count": null`.  toot's
// object.PollOption declares VotesCount as an int, which cannot be null, and toot belongs to
// benpate, so the long-term fix is upstream (a *int there).  Until then model.PollView.Toot writes
// model.PollHiddenCount (-1, which no real count can be) and every JSON writer of the Mastodon API
// rewrites it to null on the way out: echo's serializer (every REST answer, statuses and polls alike)
// and the streaming API's encoder.  A negative count never reaches a client.

// hiddenPollCount matches a hidden option count however the encoder spaced it.  The sentinel must be
// followed by the end of its value (a comma, a closing brace or bracket, or white space), so a number
// that only starts with it, such as -1.5 or -12, is never touched.
var hiddenPollCount = regexp.MustCompile(`"votes_count":(\s*)` + regexp.QuoteMeta(jsonInt(model.PollHiddenCount)) + `([,}\]\s])`)

func jsonInt(value int) string {
	result, _ := json.Marshal(value)
	return string(result)
}

// NullHiddenPollCounts rewrites every hidden poll option count in an encoded body to null
func NullHiddenPollCounts(body []byte) []byte {

	// Cheap test first: almost no body carries a poll at all
	if !bytes.Contains(body, []byte(`"votes_count"`)) {
		return body
	}

	return hiddenPollCount.ReplaceAll(body, []byte(`"votes_count":${1}null${2}`))
}

// marshalJSON encodes a value for the Mastodon API, cleaned of unsafe remote text, with hidden poll counts as null.
// host is this server's address (see cleaner).  media serves other servers' pictures through this one, and may be nil.
func marshalJSON(value any, host string, media MediaRewriter) ([]byte, error) {

	result, err := json.Marshal(sanitizeEntityWith(value, host, media))

	if err != nil {
		return nil, err
	}

	return NullHiddenPollCounts(result), nil
}

// JSONSerializer is echo's JSON serializer, with hidden poll counts written as null on the Mastodon
// API's routes (/api/...).  server.go installs it for the whole server, so every other route is
// encoded exactly as echo's default does, streamed and untouched.
type JSONSerializer struct {
	echo.DefaultJSONSerializer

	// Host returns the address of the domain a request was made to (e.g. "https://example.com").  It
	// is how an account whose image link had to be dropped gets the default avatar or header back.
	// When nil, or when it returns "", such an image is left blank.
	Host func(request *http.Request) string

	// Media returns the rewriter that serves other servers' pictures through the domain a request was made to
	// (see MediaRewriter), or nil to leave them alone.  When nil, every address is left as it is.
	Media func(request *http.Request) MediaRewriter
}

// Serialize encodes the value as echo does, then, on an /api/ route, cleans remote text first and
// nulls any hidden poll count afterwards
func (serializer JSONSerializer) Serialize(ctx echo.Context, value any, indent string) error {

	if !isMastodonAPIPath(ctx) {
		return serializer.DefaultJSONSerializer.Serialize(ctx, value, indent)
	}

	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)

	if indent != "" {
		encoder.SetIndent("", indent)
	}

	if err := encoder.Encode(sanitizeEntityWith(value, serializer.hostFor(ctx), serializer.mediaFor(ctx))); err != nil {
		return err
	}

	_, err := ctx.Response().Write(NullHiddenPollCounts(buffer.Bytes()))
	return err
}

// hostFor returns the address of the domain that the request is for, or "" when it is not known
func (serializer JSONSerializer) hostFor(ctx echo.Context) string {

	if serializer.Host == nil {
		return ""
	}

	return serializer.Host(ctx.Request())
}

// mediaFor returns the picture rewriter for the domain that the request is for, or nil
func (serializer JSONSerializer) mediaFor(ctx echo.Context) MediaRewriter {

	if serializer.Media == nil {
		return nil
	}

	return serializer.Media(ctx.Request())
}

// isMastodonAPIPath returns TRUE for a request to the Mastodon API, by its route or, for a request
// that matched no route, its URL
func isMastodonAPIPath(ctx echo.Context) bool {

	if path := ctx.Path(); path != "" {
		return strings.HasPrefix(path, "/api/")
	}

	return strings.HasPrefix(ctx.Request().URL.Path, "/api/")
}
