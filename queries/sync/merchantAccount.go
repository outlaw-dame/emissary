package sync

import (
	"context"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/benpate/derp"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// merchantAccountUniqueIndex names the index that allows one live Stripe Connect MerchantAccount
// per (User, liveMode). Like the Following index, its presence proves the collection has already
// been cleaned up, so the cleanup scan only runs until the index exists.
const merchantAccountUniqueIndex = "idx_MerchantAccount_StripeConnect_Unique"

// MerchantAccount synchronizes the MongoDB indexes for the MerchantAccount collection
func MerchantAccount(ctx context.Context, database *mongo.Database) error {

	const location = "queries.sync.MerchantAccount"

	log.Trace().Str("database", database.Name()).Str("collection", "MerchantAccount").Msg("COLLECTION:")

	indexes := indexer.IndexSet{

		// idx_MerchantAccount_Recycle serves the nightly RecycleDomain purge (deleteDate > 0).
		"idx_MerchantAccount_Recycle": recycleIndex(),

		"idx_MerchantAccount_User": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "_id", Value: 1},
			},
		},
	}

	// Old servers let every click on "connect Stripe" make a new MerchantAccount, so duplicates may
	// exist. Collapse them where that is safe, and only build the unique index if nothing is left
	// that would break it. A failure here is reported, not fatal: the other indexes still sync, and
	// the next startup tries again.
	collection := database.Collection("MerchantAccount")
	clean, err := deduplicateMerchantAccounts(ctx, database, collection)

	if err != nil {
		derp.Report(derp.Wrap(err, location, "Removing duplicate MerchantAccounts", database.Name()))
	}

	if clean && err == nil {
		indexes[merchantAccountUniqueIndex] = mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "type", Value: 1},
				{Key: "liveMode", Value: 1},
			},
			Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.D{
				{Key: "type", Value: model.ConnectionProviderStripeConnect},
				{Key: "deleteDate", Value: 0},
			}),
		}
	}

	return indexer.Sync(ctx, collection, indexes)
}

// merchantAccountRecord is the part of a MerchantAccount needed to choose which duplicate survives
type merchantAccountRecord struct {
	MerchantAccountID primitive.ObjectID `bson:"merchantAccountId"`
	CreateDate        int64              `bson:"createDate"`
}

// merchantAccountGroup holds every live Stripe Connect account that one User has in one mode
type merchantAccountGroup struct {
	Accounts []merchantAccountRecord `bson:"accounts"`
}

// deduplicateMerchantAccounts soft-deletes duplicate Stripe Connect MerchantAccounts so that the
// unique index can be built. It returns TRUE when the collection is clean and the index is safe to
// create.
//
// A duplicate that a Product or Privilege points at is never removed, because that would orphan
// the record. Of each (User, liveMode) set, the account kept is the one that is referenced, or the
// oldest when none is. When more than one is referenced, the unreferenced ones are still removed,
// but the set is reported and FALSE is returned, since an administrator has to merge those by hand.
func deduplicateMerchantAccounts(ctx context.Context, database *mongo.Database, collection *mongo.Collection) (bool, error) {

	const location = "queries.sync.deduplicateMerchantAccounts"

	indexed, err := indexExists(ctx, collection, merchantAccountUniqueIndex)

	if err != nil {
		return false, derp.Wrap(err, location, "Looking for the unique index")
	}

	if indexed {
		return true, nil
	}

	pipeline := []bson.M{
		{"$match": bson.M{"type": model.ConnectionProviderStripeConnect, "deleteDate": 0}},
		{"$group": bson.M{
			"_id": bson.M{"userId": "$userId", "liveMode": "$liveMode"},
			"accounts": bson.M{"$push": bson.M{
				"merchantAccountId": "$_id",
				"createDate":        "$createDate",
			}},
		}},
		{"$match": bson.M{"accounts.1": bson.M{"$exists": true}}},
	}

	cursor, err := collection.Aggregate(ctx, pipeline, options.Aggregate().SetAllowDiskUse(true))

	if err != nil {
		return false, derp.Wrap(err, location, "Grouping MerchantAccounts by User and mode")
	}

	groups := make([]merchantAccountGroup, 0)

	if err := cursor.All(ctx, &groups); err != nil {
		return false, derp.Wrap(err, location, "Reading MerchantAccounts from cursor")
	}

	clean := true
	displaced := make([]primitive.ObjectID, 0)

	for _, group := range groups {

		ids := make([]primitive.ObjectID, 0, len(group.Accounts))
		for _, account := range group.Accounts {
			ids = append(ids, account.MerchantAccountID)
		}

		referenced, err := referencedMerchantAccounts(ctx, database, ids)

		if err != nil {
			return false, derp.Wrap(err, location, "Looking for records that use these accounts")
		}

		survivors, removed := splitMerchantAccountGroup(group.Accounts, referenced)
		displaced = append(displaced, removed...)

		if len(survivors) > 1 {
			clean = false
			log.Warn().
				Str("database", database.Name()).
				Int("count", len(survivors)).
				Msg("A User has several Stripe Connect accounts that are all in use. Merge them by hand, then restart, to enable the unique index")
		}
	}

	if len(displaced) > 0 {

		now := time.Now().UnixMilli()

		update := bson.M{
			"$set": bson.M{"deleteDate": now, "updateDate": now, "note": "Removed duplicate Stripe Connect account"},
			"$inc": bson.M{"signature": 1},
		}

		if _, err := collection.UpdateMany(ctx, bson.M{"_id": bson.M{"$in": displaced}, "deleteDate": 0}, update); err != nil {
			return false, derp.Wrap(err, location, "Removing duplicate MerchantAccounts")
		}

		log.Info().Str("database", database.Name()).Int("count", len(displaced)).Msg("Removed duplicate Stripe Connect accounts")
	}

	return clean, nil
}

// splitMerchantAccountGroup decides which accounts of one duplicate set stay and which go.
// Every referenced account stays. If none is referenced, the oldest stays.
func splitMerchantAccountGroup(accounts []merchantAccountRecord, referenced map[primitive.ObjectID]bool) (survivors []primitive.ObjectID, removed []primitive.ObjectID) {

	oldest := accounts[0]

	for _, account := range accounts {

		if account.CreateDate < oldest.CreateDate {
			oldest = account
		}

		if referenced[account.MerchantAccountID] {
			survivors = append(survivors, account.MerchantAccountID)
		}
	}

	if len(survivors) == 0 {
		survivors = append(survivors, oldest.MerchantAccountID)
	}

	keep := make(map[primitive.ObjectID]bool, len(survivors))
	for _, id := range survivors {
		keep[id] = true
	}

	for _, account := range accounts {
		if !keep[account.MerchantAccountID] {
			removed = append(removed, account.MerchantAccountID)
		}
	}

	return survivors, removed
}

// referencedMerchantAccounts returns the subset of the given IDs that a Product or Privilege uses.
// Deleted rows count too, because a deleted Product can still be restored.
func referencedMerchantAccounts(ctx context.Context, database *mongo.Database, ids []primitive.ObjectID) (map[primitive.ObjectID]bool, error) {

	const location = "queries.sync.referencedMerchantAccounts"

	result := make(map[primitive.ObjectID]bool)

	for _, name := range []string{"Product", "Privilege"} {

		values, err := database.Collection(name).Distinct(ctx, "merchantAccountId", bson.M{"merchantAccountId": bson.M{"$in": ids}})

		if err != nil {
			return nil, derp.Wrap(err, location, "Reading "+name+" references")
		}

		for _, value := range values {
			if id, ok := value.(primitive.ObjectID); ok {
				result[id] = true
			}
		}
	}

	return result, nil
}
