package model

import (
	"net/url"

	"github.com/benpate/data/journal"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/toot/object"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TagFollow records that a local User follows a hashtag, as Mastodon's tag_follows does.  The User
// follows the TAG, not an account: posts carrying it reach their newsfeed as the author's own post,
// whichever server or relay delivered them, and no Following row is ever made for a relay.
// TagFollows are hard-deleted on unfollow, so a live row always means "this User follows this tag",
// and the server-level relay subscription counts these rows to decide whether anyone still does.
type TagFollow struct {
	TagFollowID primitive.ObjectID `json:"tagFollowId" bson:"_id"`    // Unique ID of this TagFollow
	UserID      primitive.ObjectID `json:"userId"      bson:"userId"` // The local User who follows the tag
	Name        string             `json:"name"        bson:"name"`   // The tag as the User first typed it, without "#"
	Value       string             `json:"value"       bson:"value"`  // The tag normalized by NormalizeHashtag; the identity and match key

	journal.Journal `json:"-" bson:",inline"`
}

// NewTagFollow returns a fully initialized TagFollow
func NewTagFollow() TagFollow {
	return TagFollow{
		TagFollowID: primitive.NewObjectID(),
	}
}

// TagFollowFields returns the database fields required to populate a TagFollow
func TagFollowFields() []string {
	return []string{"_id", "userId", "name", "value", "createDate"}
}

// Fields returns the database fields required to populate a TagFollow
func (tagFollow TagFollow) Fields() []string {
	return TagFollowFields()
}

// ID returns the primary key of this TagFollow, as a string
func (tagFollow TagFollow) ID() string {
	return tagFollow.TagFollowID.Hex()
}

// DisplayName returns the tag as it is shown: its first spelling, or its value when none was kept
func (tagFollow TagFollow) DisplayName() string {

	if tagFollow.Name != "" {
		return tagFollow.Name
	}

	return tagFollow.Value
}

// Toot returns this TagFollow as a Mastodon-API Tag, which is always followed
func (tagFollow TagFollow) Toot(host string) object.Tag {
	return object.Tag{
		Name:      tagFollow.DisplayName(),
		URL:       host + "/tags/" + url.PathEscape(tagFollow.Value),
		History:   []object.TagHistory{},
		Following: true,
	}
}

// GetRank returns the paging rank of this TagFollow (its creation time)
func (tagFollow TagFollow) GetRank() int64 {
	return tagFollow.CreateDate
}

/******************************************
 * Schema
 ******************************************/

// TagFollowSchema returns the rosetta schema that describes a TagFollow
func TagFollowSchema() schema.Element {
	return schema.Object{
		Properties: schema.ElementMap{
			"tagFollowId": schema.String{Format: "objectId"},
			"userId":      schema.String{Format: "objectId", Required: true},
			"name":        schema.String{Required: true, MaxLength: 256},
			"value":       schema.String{Format: "unsafe-any", Required: true, MaxLength: 512},
		},
	}
}

// GetPointer returns a pointer to the named property. Implements schema.PointerGetter.
func (tagFollow *TagFollow) GetPointer(name string) (any, bool) {

	switch name {

	case "name":
		return &tagFollow.Name, true

	case "value":
		return &tagFollow.Value, true
	}

	return nil, false
}

// GetStringOK returns the named property. Implements schema.StringGetter.
func (tagFollow *TagFollow) GetStringOK(name string) (string, bool) {

	switch name {

	case "tagFollowId":
		return tagFollow.TagFollowID.Hex(), true

	case "userId":
		return tagFollow.UserID.Hex(), true
	}

	return "", false
}

// SetString writes the named property. Implements schema.StringSetter.
func (tagFollow *TagFollow) SetString(name string, value string) bool {

	switch name {

	case "tagFollowId":
		if objectID, err := primitive.ObjectIDFromHex(value); err == nil {
			tagFollow.TagFollowID = objectID
			return true
		}

	case "userId":
		if objectID, err := primitive.ObjectIDFromHex(value); err == nil {
			tagFollow.UserID = objectID
			return true
		}
	}

	return false
}
