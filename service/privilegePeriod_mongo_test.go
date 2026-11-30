package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	querysync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/id"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestKeptAccess_ListsAndSingleChecksAgree builds "yours to keep" from a real lapsed purchase and
// checks that the list criteria (KeptCriteria, used by every htmx list) and the single-item check
// (KeepsAccess, used by hasPrivilege) agree on every Stream: kept while subscribed, not before or
// after, and never for a Circle the purchase did not grant.
func TestKeptAccess_ListsAndSingleChecksAgree(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, querysync.PrivilegePeriod(context.Background(), database))
	session := newStreamTokenSession(t, database)
	ctx := context.Background()

	privilegeService := &Privilege{}
	permissionService := &Permission{privilegeService: privilegeService}

	// A purchase active from 1,000,000s to 2,000,000s (stored in milliseconds)
	identity := model.NewIdentity()
	identity.IdentityID = primitive.NewObjectID()
	identity.EmailAddress = "kept@example.com"

	purchase := model.NewPrivilege()
	purchase.UserID = primitive.NewObjectID()
	purchase.IdentityID = identity.IdentityID
	purchase.CircleID = primitive.NewObjectID()
	purchase.IdentifierType = model.IdentifierTypeEmail
	purchase.IdentifierValue = identity.EmailAddress
	purchase.RemotePurchaseID = "sub_kept"

	require.NoError(t, queries.OpenPrivilegePeriod(ctx, session, &purchase, 1_000_000_000))
	require.NoError(t, queries.ClosePrivilegePeriod(ctx, session, purchase.PrivilegeID, 2_000_000_000))

	otherCircle := primitive.NewObjectID()

	type sample struct {
		name        string
		allow       primitive.ObjectID
		publishDate int64
		kept        bool
	}

	samples := []sample{
		{"before the purchase", purchase.CircleID, 999_999, false},
		{"at the start", purchase.CircleID, 1_000_000, true},
		{"during", purchase.CircleID, 1_500_000, true},
		{"at the end", purchase.CircleID, 2_000_000, false},
		{"after", purchase.CircleID, 2_500_000, false},
		{"another circle, during", otherCircle, 1_500_000, false},
	}

	streams := database.Collection("Stream")

	for _, sample := range samples {
		_, err := streams.InsertOne(ctx, bson.M{
			"_id":          primitive.NewObjectID(),
			"label":        sample.name,
			"defaultAllow": bson.A{sample.allow},
			"publishDate":  sample.publishDate,
			"deleteDate":   0,
		})
		require.NoError(t, err)
	}

	// Lists: run the criteria through the same data layer the builders use
	kept := permissionService.KeptCriteria(session, &identity)
	require.Len(t, kept, 1)

	var listed []struct {
		Label string `bson:"label"`
	}

	criteria := exp.Equal("deleteDate", 0).And(exp.Or(kept...))
	require.NoError(t, session.Collection("Stream").Query(&listed, criteria))

	labels := map[string]bool{}
	for _, item := range listed {
		labels[item.Label] = true
	}

	// Single items: the hasPrivilege fallback
	for _, sample := range samples {

		require.Equal(t, sample.kept, labels[sample.name], "list: "+sample.name)

		single, err := privilegeService.KeepsAccess(session, &identity, sample.publishDate, sample.allow)
		require.NoError(t, err)
		require.Equal(t, sample.kept, single, "single: "+sample.name)
	}

	// A stranger keeps nothing
	stranger := model.NewIdentity()
	stranger.IdentityID = primitive.NewObjectID()
	require.Empty(t, permissionService.KeptCriteria(session, &stranger))

	single, err := privilegeService.KeepsAccess(session, &stranger, 1_500_000, id.Slice{purchase.CircleID}...)
	require.NoError(t, err)
	require.False(t, single)
}
