package mastodon

import (
	"bytes"
	"encoding/json"
	"regexp"

	"github.com/EmissarySocial/emissary/model"
	"github.com/labstack/echo/v4"
)

// A poll option's count that the viewer may not see is Mastodon's `"votes_count": null`.  toot's
// object.PollOption declares VotesCount as an int, which cannot be null, and toot belongs to
// benpate, so the long-term fix is upstream (a *int there).  Until then model.PollView.Toot writes
// model.PollHiddenCount (-1, which no real count can be) and every JSON writer of the Mastodon API
// rewrites it to null on the way out: echo's serializer (every REST answer, statuses and polls alike)
// and the streaming API's encoder.  A negative count never reaches a client.

// hiddenPollCount matches a hidden option count however the encoder spaced it
var hiddenPollCount = regexp.MustCompile(`"votes_count":(\s*)` + regexp.QuoteMeta(jsonInt(model.PollHiddenCount)) + `\b`)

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

	return hiddenPollCount.ReplaceAll(body, []byte(`"votes_count":${1}null`))
}

// marshalJSON encodes a value for the Mastodon API, with hidden poll counts as null
func marshalJSON(value any) ([]byte, error) {

	result, err := json.Marshal(value)

	if err != nil {
		return nil, err
	}

	return NullHiddenPollCounts(result), nil
}

// JSONSerializer is echo's JSON serializer, with hidden poll counts written as null.  server.go
// installs it for the whole server; it changes nothing in a body that holds no hidden count.
type JSONSerializer struct {
	echo.DefaultJSONSerializer
}

// Serialize encodes the value as echo does, then nulls any hidden poll count
func (serializer JSONSerializer) Serialize(ctx echo.Context, value any, indent string) error {

	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)

	if indent != "" {
		encoder.SetIndent("", indent)
	}

	if err := encoder.Encode(value); err != nil {
		return err
	}

	_, err := ctx.Response().Write(NullHiddenPollCounts(buffer.Bytes()))
	return err
}
