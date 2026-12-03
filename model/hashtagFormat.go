package model

import (
	"strings"

	"github.com/benpate/derp"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/rosetta/schema/format"
	"golang.org/x/text/unicode/norm"
)

// SchemaFormatHashtag is the schema format of a field that holds one hashtag, such as a Recommends list's topic
// (User.RecommendsTopic).  It stores the name without "#", as the owner spelled it, accepts an empty value, and
// refuses anything HashtagAsTyped refuses (a space, a second "#", punctuation, no letter), so a form shows the
// problem instead of the field being ignored later.
const SchemaFormatHashtag = "hashtag"

// init registers SchemaFormatHashtag with rosetta, which accepts a format only before its first schema lookup
func init() {
	schema.UseFormat(SchemaFormatHashtag, hashtagFormat)
}

// hashtagFormat is the rosetta format behind SchemaFormatHashtag
func hashtagFormat(_ string) format.StringFormat {

	return func(value string) (string, error) {

		if strings.TrimLeft(strings.TrimSpace(value), "#＃") == "" {
			return "", nil
		}

		name, ok := HashtagAsTyped(value)

		if !ok {
			return "", derp.Validation("Must be one hashtag, such as #poetry.")
		}

		return name, nil
	}
}

// HashtagAsTyped returns one hashtag as its owner spelled it, without a leading "#", and FALSE unless
// NormalizeHashtag accepts it AND every character of it is one a hashtag may hold.  NormalizeHashtag alone is
// not enough, because it drops every other character silently: "<b>poetry</b>" and "poetry!" pass it, while
// their raw spelling, which is what is stored and published, is not a hashtag at all.
func HashtagAsTyped(value string) (string, bool) {

	value = strings.TrimLeft(strings.TrimSpace(value), "#＃")

	if _, ok := NormalizeHashtag(value); !ok {
		return "", false
	}

	for _, char := range norm.NFKC.String(value) {
		if !isHashtagCharacter(char) {
			return "", false
		}
	}

	return value, true
}
