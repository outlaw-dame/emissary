package activitypub_user

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A context's items are read by its ParentID; every other Collection on this route keeps the UserID, so
// a Stream's Likes, Dislikes, and Shares (created public whatever the Stream's sharing) are never listed here
func TestUserCollectionItemParentID(t *testing.T) {

	userID := primitive.NewObjectID()
	streamID := primitive.NewObjectID()

	record := model.NewCollection()
	record.ParentID = streamID
	record.ParentType = model.CollectionParentTypeStream

	record.CollectionType = model.CollectionTypeContext
	require.Equal(t, streamID, userCollectionItemParentID(&record, userID))

	for _, collectionType := range []string{model.CollectionTypeLikes, model.CollectionTypeDislikes, model.CollectionTypeShares, model.CollectionTypeReplies, ""} {
		record.CollectionType = collectionType
		require.Equal(t, userID, userCollectionItemParentID(&record, userID), collectionType)
	}

	// A context with no parent (never written by CalcContext) falls back to the UserID
	record.CollectionType = model.CollectionTypeContext
	record.ParentID = primitive.NilObjectID
	require.Equal(t, userID, userCollectionItemParentID(&record, userID))
}
