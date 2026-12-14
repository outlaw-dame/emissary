package model

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SavedCollection records that a User saved a Collection (a publication's Recommends list) to come back to.
// A Collection is named by the hex UserID of the User who owns it.  There is at most one row per User per
// Collection, which the unique index idx_SavedCollection_User_Collection enforces, and rows are only ever
// inserted (by one upsert) or hard-deleted, so the struct carries no journal.
type SavedCollection struct {
	SavedCollectionID primitive.ObjectID `json:"savedCollectionId" bson:"_id"`          // Unique ID of this SavedCollection
	UserID            primitive.ObjectID `json:"userId"            bson:"userId"`       // The local User who saved the Collection
	CollectionID      string             `json:"collectionId"      bson:"collectionId"` // The Collection's id: its owner's UserID, as lowercase hex
	CreateDate        int64              `json:"createDate"        bson:"createDate"`   // Unix epoch MILLISECONDS when it was first saved
}

// SavedCollectionFields returns the database fields required to populate a SavedCollection
func SavedCollectionFields() []string {
	return []string{"_id", "userId", "collectionId", "createDate"}
}

// Fields returns the database fields required to populate a SavedCollection
func (saved SavedCollection) Fields() []string {
	return SavedCollectionFields()
}

// ID returns the primary key of this SavedCollection, as a string
func (saved SavedCollection) ID() string {
	return saved.SavedCollectionID.Hex()
}
