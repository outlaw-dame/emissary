package model

import (
	"math"
	"testing"

	"github.com/EmissarySocial/emissary/tools/id"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestPrivilegePeriod_Covers pins the boundaries of "yours to keep": the start is inclusive, the
// end exclusive, an open period covers everything after its start, and the "unpublished" and
// "unscheduled" sentinels are never kept
func TestPrivilegePeriod_Covers(t *testing.T) {

	period := PrivilegePeriod{StartDate: 1_000_000, EndDate: 2_000_000} // milliseconds

	require.False(t, period.Covers(999), "before the start")
	require.True(t, period.Covers(1000), "at the start")
	require.True(t, period.Covers(1999), "inside")
	require.False(t, period.Covers(2000), "at the end")
	require.False(t, period.Covers(3000), "after the end")

	// A start that is not a whole second: 1000.5 seconds
	uneven := PrivilegePeriod{StartDate: 1_000_500, EndDate: 2_000_500}
	require.False(t, uneven.Covers(1000))
	require.True(t, uneven.Covers(1001))
	require.True(t, uneven.Covers(2000))
	require.False(t, uneven.Covers(2001))

	open := PrivilegePeriod{StartDate: 1_000_000}
	require.True(t, open.IsActive())
	require.True(t, open.Covers(5_000_000_000))

	require.False(t, open.Covers(0), "unpublished")
	require.False(t, open.Covers(math.MaxInt64), "unscheduled")
}

// TestPrivilegePeriod_Grant matches any granted Circle or Product
func TestPrivilegePeriod_Grant(t *testing.T) {

	circle, product, other := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	period := PrivilegePeriod{Grants: id.Slice{circle, product}}

	require.True(t, period.Grant(other, product))
	require.True(t, period.Grant(circle))
	require.False(t, period.Grant(other))
	require.False(t, period.Grant())
}

// TestStream_KeepDate keeps only what was published
func TestStream_KeepDate(t *testing.T) {

	stream := NewStream()
	stream.PublishDate = 1_700_000_000
	stream.UnPublishDate = math.MaxInt64
	require.Equal(t, int64(1_700_000_000), stream.KeepDate())

	stream.DeleteDate = 1
	require.Zero(t, stream.KeepDate(), "deleted")
}
