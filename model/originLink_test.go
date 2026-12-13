package model

import (
	"testing"

	"github.com/benpate/rosetta/schema"
)

// TestOriginLink verifies that every OriginLink property round-trips through the schema
func TestOriginLink(t *testing.T) {

	origin := NewOriginLink()

	s := schema.New(OriginLinkSchema())

	table := []tableTestItem{
		{"type", "PRIMARY", nil},
		{"followingId", "123412341234123412341234", nil},
		{"label", "TEST-LABEL", nil},
		{"url", "https://test.url", nil},
		{"iconUrl", "https://test.image.url", nil},
	}

	tableTest_Schema(t, &s, &origin, table)
}

// TestOriginLink_CollectionIcon gives a Collection origin its own icon, apart from the generic fallback
func TestOriginLink_CollectionIcon(t *testing.T) {

	origin := OriginLink{Type: OriginTypeCollection}

	if origin.Icon() != "bookmark" {
		t.Fatalf("unexpected icon %q", origin.Icon())
	}

	s := schema.New(OriginLinkSchema())

	if err := s.Set(&origin, "type", OriginTypeCollection); err != nil {
		t.Fatalf("the schema should accept COLLECTION: %v", err)
	}
}
