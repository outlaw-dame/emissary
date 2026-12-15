package model

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/benpate/derp"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const aliasTestProfile = "https://new.example/@000000000000000000000001"

func TestNormalizeAlsoKnownAs_Accepts(t *testing.T) {

	result, err := NormalizeAlsoKnownAs([]string{
		"  https://old.example/users/a ",
		"https://old.example/users/a", // repeat
		"",
		"https://other.example/@b",
	}, aliasTestProfile)

	require.NoError(t, err)
	require.Equal(t, []string{"https://old.example/users/a", "https://other.example/@b"}, result)

	empty, err := NormalizeAlsoKnownAs(nil, aliasTestProfile)
	require.NoError(t, err)
	require.Nil(t, empty)

	blanks, err := NormalizeAlsoKnownAs([]string{"", "  "}, aliasTestProfile)
	require.NoError(t, err)
	require.Nil(t, blanks)

	// The cap itself is allowed
	full := make([]string, 0, UserAlsoKnownAsMax)
	for index := range UserAlsoKnownAsMax {
		full = append(full, "https://old.example/users/"+string(rune('a'+index)))
	}
	result, err = NormalizeAlsoKnownAs(full, aliasTestProfile)
	require.NoError(t, err)
	require.Len(t, result, UserAlsoKnownAsMax)
}

func TestNormalizeAlsoKnownAs_RefusesHostileInput(t *testing.T) {

	tooMany := make([]string, UserAlsoKnownAsMax+1)
	for index := range tooMany {
		tooMany[index] = "https://old.example/users/" + string(rune('a'+index))
	}

	// Blanks and repeats do not make a list shorter, because the count is checked first
	blankPadding := make([]string, UserAlsoKnownAsMax+1)

	cases := map[string][]string{
		"TooManyEntries":    tooMany,
		"TooManyBlanks":     blankPadding,
		"HugeString":        {"https://old.example/" + strings.Repeat("a", 1<<20)},
		"JustOverTheLimit":  {"https://old.example/" + strings.Repeat("a", UserAlsoKnownAsMaxLength)},
		"ControlCharacter":  {"https://old.example/a\x00b"},
		"Newline":           {"https://old.example/a\nb"},
		"InnerSpace":        {"https://old.example/a b"},
		"DeleteCharacter":   {"https://old.example/a\x7fb"},
		"Backslash":         {"https://old.example\\@evil.example/"},
		"NotAURL":           {"not a url"},
		"Relative":          {"/users/a"},
		"JavaScript":        {"javascript:alert(1)"},
		"DataURL":           {"data:text/html,hi"},
		"File":              {"file:///etc/passwd"},
		"PlainHTTP":         {"http://old.example/users/a"},
		"Userinfo":          {"https://victim.example@evil.example/users/a"},
		"UserinfoPassword":  {"https://user:pass@old.example/users/a"},
		"Fragment":          {"https://old.example/users/a#main-key"},
		"NoHost":            {"https:///users/a"},
		"OpaqueForm":        {"https:old.example/users/a"},
		"NonASCIIHost":      {"https://ex\u00e4mple.com/a"},
		"OwnProfile":        {aliasTestProfile},
		"OwnProfileSlash":   {aliasTestProfile + "/"},
		"OwnProfileCasing":  {strings.ToUpper(aliasTestProfile)},
		"OneBadAmongGood":   {"https://old.example/users/a", "javascript:alert(1)"},
		"BadAfterBlankTail": {"", "ftp://old.example/a"},
	}

	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			result, err := NormalizeAlsoKnownAs(values, aliasTestProfile)
			require.Error(t, err)
			require.True(t, derp.IsBadRequest(err), "%v", err)
			require.Nil(t, result)
		})
	}
}

// A development server runs on http, and only then may an alias be http
func TestNormalizeAlsoKnownAs_HTTPOnlyOnADevelopmentServer(t *testing.T) {

	result, err := NormalizeAlsoKnownAs([]string{"http://localhost:8081/@a"}, "http://localhost:8080/@000000000000000000000001")
	require.NoError(t, err)
	require.Equal(t, []string{"http://localhost:8081/@a"}, result)

	_, err = NormalizeAlsoKnownAs([]string{"http://localhost:8081/@a"}, aliasTestProfile)
	require.Error(t, err)
}

func TestUser_NormalizeAliasFields(t *testing.T) {

	user := NewUser()
	user.AlsoKnownAs = sliceof.String{" https://old.example/users/a ", "https://old.example/users/a"}
	require.NoError(t, user.NormalizeAliasFields(aliasTestProfile))
	require.Equal(t, sliceof.String{"https://old.example/users/a"}, user.AlsoKnownAs)

	// A refused list is left as it was
	user.AlsoKnownAs = sliceof.String{"javascript:alert(1)"}
	require.Error(t, user.NormalizeAliasFields(aliasTestProfile))
	require.Equal(t, sliceof.String{"javascript:alert(1)"}, user.AlsoKnownAs)
}

// The aliases are read and written through the schema, and the schema holds the same bounds
func TestUser_AlsoKnownAs_Schema(t *testing.T) {

	user := NewUser()

	pointer, ok := user.GetPointer("alsoKnownAs")
	require.True(t, ok)
	require.Same(t, &user.AlsoKnownAs, pointer)

	property, ok := UserSchema().(schema.Object).Properties["alsoKnownAs"].(schema.Array)
	require.True(t, ok)
	require.Equal(t, UserAlsoKnownAsMax, property.MaxLength)
	require.Equal(t, UserAlsoKnownAsMaxLength, property.Items.(schema.String).MaxLength)
}

// The actor document says nothing about aliases or a move until there is something to say, and says each in the
// form a Move check reads
func TestUser_GetJSONLD_AliasesAndMove(t *testing.T) {

	user := NewUser()
	user.ProfileURL = aliasTestProfile
	user.Username = "alice"

	plain := user.GetJSONLD()
	require.NotContains(t, plain, PropertyAlsoKnownAs)
	require.NotContains(t, plain, PropertyMovedTo)
	plainContext, err := json.Marshal(plain["@context"])
	require.NoError(t, err)
	require.NotContains(t, string(plainContext), "alsoKnownAs")

	// An empty (non-nil) list is the same as none
	user.AlsoKnownAs = sliceof.String{}
	require.NotContains(t, user.GetJSONLD(), PropertyAlsoKnownAs)

	user.AlsoKnownAs = sliceof.String{"https://old.example/users/a"}
	withAlias := user.GetJSONLD()
	require.Equal(t, []string{"https://old.example/users/a"}, withAlias[PropertyAlsoKnownAs])
	require.NotContains(t, withAlias, PropertyMovedTo)
	withContext, err := json.Marshal(withAlias["@context"])
	require.NoError(t, err)
	require.Contains(t, string(withContext), "as:alsoKnownAs")

	// The published list is a copy, so a caller changing the document cannot change the User
	withAlias[PropertyAlsoKnownAs].([]string)[0] = "https://evil.example/x"
	require.Equal(t, "https://old.example/users/a", user.AlsoKnownAs[0])

	user.AlsoKnownAs = nil
	user.MovedTo = "https://third.example/users/c"
	moved := user.GetJSONLD()
	require.Equal(t, "https://third.example/users/c", moved[PropertyMovedTo])
	require.NotContains(t, moved, PropertyAlsoKnownAs)
}

// Publishing the keys changes the document only for a User who set them: the fingerprint of everyone else is
// the one it was, so nobody federates an Update because this field exists
func TestUser_GetJSONLD_FingerprintStableWithoutAliases(t *testing.T) {

	build := func() User {
		user := NewUser()
		user.UserID = primitive.NilObjectID // pin the ID so every call builds the same document
		user.ProfileURL = aliasTestProfile
		user.Username = "alice"
		return user
	}

	first, err := build().CalcProfileFingerprint()
	require.NoError(t, err)

	withEmpty := build()
	withEmpty.AlsoKnownAs = sliceof.String{}
	second, err := withEmpty.CalcProfileFingerprint()
	require.NoError(t, err)
	require.Equal(t, first, second)
}
