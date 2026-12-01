package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/id"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// spoolingSession wraps a real session so the post-commit tasks it publishes can be read back
type spoolingSession struct {
	data.Session
	tasks *postcommit.Tasks
}

func (s spoolingSession) Context() context.Context {
	return postcommit.WithContext(s.Session.Context(), s.tasks)
}

// TestIdentity_RefreshPrivileges_AppendsAccessLogOnlyOnChange pins when an open page is told to reload: when
// an Identity gains or loses a Circle or Product, and never when a refresh leaves its access as it was.
func TestIdentity_RefreshPrivileges_AppendsAccessLogOnlyOnChange(t *testing.T) {

	database := newDomainTestDatabase(t)
	realSession := newStreamTokenSession(t, database)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: realSession, tasks: tasks}
	ctx := context.Background()

	privilegeService := &Privilege{}
	identityService := &Identity{privilegeService: privilegeService, host: "https://example.test"}

	identity := model.NewIdentity()
	identity.EmailAddress = "reader@example.test"
	identity.CreateDate = 1 // already saved, so Save updates it rather than inserting it again
	_, insertErr := database.Collection("Identity").InsertOne(ctx, identity)
	require.NoError(t, insertErr)

	accessTasks := func() []mapof.Any {
		result := []mapof.Any{}
		for _, task := range tasks.Drain() {
			if task.Name == "AppendAccessLog" {
				result = append(result, task.Arguments)
			}
		}
		return result
	}

	// A purchase lands: access changed, so one entry is queued, for this Identity
	circleID := primitive.NewObjectID()
	privilegeID := primitive.NewObjectID()
	privilege := model.NewPrivilege()
	privilege.PrivilegeID = privilegeID
	privilege.IdentityID = identity.IdentityID
	privilege.CircleID = circleID
	_, insertErr = database.Collection("Privilege").InsertOne(ctx, privilege)
	require.NoError(t, insertErr)

	require.NoError(t, identityService.RefreshPrivileges(session, identity.IdentityID))
	queued := accessTasks()
	require.Len(t, queued, 1)
	require.Equal(t, identity.IdentityID.Hex(), queued[0].GetString("identityId"))
	require.Equal(t, "example.test", queued[0].GetString("hostname"))

	// A refresh that changes nothing queues nothing
	require.NoError(t, identityService.RefreshPrivileges(session, identity.IdentityID))
	require.Empty(t, accessTasks())

	// The subscription ends: access changed again
	_, updateErr := database.Collection("Privilege").UpdateOne(ctx, bson.M{"_id": privilegeID}, bson.M{"$set": bson.M{"deleteDate": 1}})
	require.NoError(t, updateErr)

	require.NoError(t, identityService.RefreshPrivileges(session, identity.IdentityID))
	require.Len(t, accessTasks(), 1)
}

// TestSamePrivileges pins the set comparison that decides whether access changed
func TestSamePrivileges(t *testing.T) {

	a, b, c := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	require.True(t, samePrivileges(id.Slice{}, id.Slice{}))
	require.True(t, samePrivileges(nil, id.Slice{}))
	require.True(t, samePrivileges(id.Slice{a, b}, id.Slice{b, a}))
	require.True(t, samePrivileges(id.Slice{a, a, b}, id.Slice{b, a}))
	require.False(t, samePrivileges(id.Slice{a}, id.Slice{a, b}))
	require.False(t, samePrivileges(id.Slice{a, b}, id.Slice{a}))
	require.False(t, samePrivileges(id.Slice{a, b}, id.Slice{a, c}))
	require.False(t, samePrivileges(id.Slice{a, b}, id.Slice{a, a}))
}

// TestIdentity_Save_MergedPrivilegesAreStoredAndAnnounced covers the other way an Identity's access changes:
// saving an Identity whose identifier already holds a purchase moves that Privilege onto it (uniquify).  The
// recalculated list must be stored, and the Identity's open pages told, as RefreshPrivileges does.
func TestIdentity_Save_MergedPrivilegesAreStoredAndAnnounced(t *testing.T) {

	database := newDomainTestDatabase(t)
	realSession := newStreamTokenSession(t, database)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: realSession, tasks: tasks}
	ctx := context.Background()

	privilegeService := &Privilege{}
	identityService := &Identity{privilegeService: privilegeService, host: "https://example.test"}
	privilegeService.identityService = identityService

	// A purchase made under an email address, held by an older Identity
	older := model.NewIdentity()
	older.EmailAddress = "reader@example.test"
	older.CreateDate = 1
	_, err := database.Collection("Identity").InsertOne(ctx, older)
	require.NoError(t, err)

	circleID := primitive.NewObjectID()
	privilege := model.NewPrivilege()
	privilege.IdentityID = older.IdentityID
	privilege.CircleID = circleID
	privilege.IdentifierType = model.IdentifierTypeEmail
	privilege.IdentifierValue = "reader@example.test"
	privilege.CreateDate = 1 // already saved
	_, err = database.Collection("Privilege").InsertOne(ctx, privilege)
	require.NoError(t, err)

	// A new Identity claims the same address
	newer := model.NewIdentity()
	newer.EmailAddress = "reader@example.test"
	require.NoError(t, identityService.Save(session, &newer, "Claimed by guest code"))

	// The merged Privilege is stored on the new Identity, not only held in memory
	stored := model.NewIdentity()
	require.NoError(t, identityService.LoadByID(realSession, newer.IdentityID, &stored))
	require.Contains(t, stored.PrivilegeIDs, circleID)

	// And its open pages are told
	announced := 0
	for _, task := range tasks.Drain() {
		if task.Name == "AppendAccessLog" && task.Arguments.GetString("identityId") == newer.IdentityID.Hex() {
			announced++
		}
	}
	require.Equal(t, 1, announced)
}
