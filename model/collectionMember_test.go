package model

import "testing"

// TestCollectionMember_IsDue covers when a member's outbox may be read
func TestCollectionMember_IsDue(t *testing.T) {

	const now = int64(1000)

	table := []struct {
		name     string
		change   func(*CollectionMember)
		expected bool
	}{
		{"new member", func(m *CollectionMember) {}, true},
		{"backing off", func(m *CollectionMember) { m.NextFetch = now + 1 }, false},
		{"backoff just ended", func(m *CollectionMember) { m.NextFetch = now }, true},
		{"held by another server", func(m *CollectionMember) { m.LeaseUntil = now + 1 }, false},
		{"lease expired", func(m *CollectionMember) { m.LeaseUntil = now }, true},
		{"gone", func(m *CollectionMember) { m.Status = CollectionMemberStatusGone }, false},
	}

	for _, item := range table {
		member := NewCollectionMember("https://remote.example/@a")
		item.change(&member)

		if member.IsDue(now) != item.expected {
			t.Errorf("%s: expected due=%v", item.name, item.expected)
		}
	}
}
