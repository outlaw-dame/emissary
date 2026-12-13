package model

import (
	"fmt"
	"testing"

	"github.com/benpate/rosetta/schema"
)

// TestNewsItemSchema returns the rosetta schema that describes a TestNewsItem
func TestNewsItemSchema(t *testing.T) {

	activity := NewNewsItem()
	s := schema.New(NewsItemSchema())

	table := []tableTestItem{
		{"newsItemId", "123456781234567812345678", nil},
		{"userId", "876543218765432187654321", nil},
		{"followingId", "abcdef218765432187654321", nil},
		{"folderId", "fedcba218765432187654321", nil},
		{"socialRole", "Article", nil},
		{"origin.url", "https://origin.url", nil},
		{"references.0.url", "https://first.reference.url", nil},
		{"references.1.url", "https://another.reference.url", nil},
		{"url", "https://message.url", nil},
		{"inReplyTo", "https://url.com", nil},
		{"stateId", "UNREAD", nil},
		{"publishDate", "123", int64(123)},
		{"readDate", 456, int64(456)},
		{"rank", "123", int64(123)},
	}

	tableTest_Schema(t, &s, &activity, table)
}

// TestNewsItem_AddCollectionIDs adds each id once, ignores blanks, and stops at the bound the schema enforces
func TestNewsItem_AddCollectionIDs(t *testing.T) {

	newsItem := NewNewsItem()

	if !newsItem.AddCollectionIDs("", "aaa", "bbb", "aaa") {
		t.Fatal("expected new ids to be reported as added")
	}

	if got := []string(newsItem.CollectionIDs); len(got) != 2 || got[0] != "aaa" || got[1] != "bbb" {
		t.Fatalf("unexpected ids: %v", got)
	}

	if newsItem.AddCollectionIDs("aaa", "bbb", "") {
		t.Fatal("repeating known ids should report no change")
	}

	for i := 0; i < NewsItemMaxCollectionIDs+10; i++ {
		newsItem.AddCollectionIDs(primitiveHex(i))
	}

	if len(newsItem.CollectionIDs) != NewsItemMaxCollectionIDs {
		t.Fatalf("expected the list to stop at %d, got %d", NewsItemMaxCollectionIDs, len(newsItem.CollectionIDs))
	}

	// The bound is the schema's own, so a full list must still normalize
	if _, err := schema.New(NewsItemSchema()).Validate(&newsItem); err != nil {
		t.Fatalf("a full list should validate: %v", err)
	}
}

// TestNewsItem_RemoveCollectionID removes only the named id
func TestNewsItem_RemoveCollectionID(t *testing.T) {

	newsItem := NewNewsItem()
	newsItem.AddCollectionIDs("aaa", "bbb")

	if !newsItem.RemoveCollectionID("aaa") {
		t.Fatal("expected the id to be removed")
	}

	if newsItem.RemoveCollectionID("aaa") {
		t.Fatal("removing it twice should report no change")
	}

	if got := []string(newsItem.CollectionIDs); len(got) != 1 || got[0] != "bbb" {
		t.Fatalf("unexpected ids: %v", got)
	}
}

// TestNewsItem_IsIndirect covers the origin types that no Following delivered
func TestNewsItem_IsIndirect(t *testing.T) {

	table := map[string]bool{
		OriginTypeTag:        true,
		OriginTypeCollection: true,
		OriginTypePrimary:    false,
		OriginTypeReply:      false,
		OriginTypeAnnounce:   false,
		OriginTypeLike:       false,
		OriginTypeDislike:    false,
		"":                   false,
	}

	for originType, expected := range table {
		newsItem := NewNewsItem()
		newsItem.Origin.Type = originType

		if newsItem.IsIndirect() != expected {
			t.Errorf("origin %q: expected indirect %v", originType, expected)
		}
	}

	newsItem := NewNewsItem()
	newsItem.Origin.Type = OriginTypeCollection

	if !newsItem.IsFromCollection() || newsItem.IsFromTag() {
		t.Fatal("a COLLECTION origin is from a collection and not from a tag")
	}
}

// primitiveHex returns a distinct 24-character id for the nth test item
func primitiveHex(n int) string {
	return fmt.Sprintf("%024x", n+1)
}
