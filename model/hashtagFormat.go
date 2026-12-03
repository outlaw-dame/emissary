package model

import (
	"strings"

	"github.com/benpate/derp"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/rosetta/schema/format"
)

// SchemaFormatHashtag is the schema format of a field that holds one hashtag, such as a Recommends list's topic
// (User.RecommendsTopic).  It stores the name without "#", as the owner spelled it, accepts an empty value, and
// refuses anything NormalizeHashtag refuses (a space, a second "#", no letter), so a form shows the problem
// instead of the field being ignored later.
const SchemaFormatHashtag = "hashtag"

// init registers SchemaFormatHashtag with rosetta, which accepts a format only before its first schema lookup
func init() {
	schema.UseFormat(SchemaFormatHashtag, hashtagFormat)
}

// hashtagFormat is the rosetta format behind SchemaFormatHashtag
func hashtagFormat(_ string) format.StringFormat {

	return func(value string) (string, error) {

		value = strings.TrimLeft(strings.TrimSpace(value), "#＃")

		if value == "" {
			return "", nil
		}

		if _, ok := NormalizeHashtag(value); !ok || strings.ContainsAny(value, " \t\r\n#＃") {
			return "", derp.Validation("Must be one hashtag, such as #poetry.")
		}

		return value, nil
	}
}
