package service

import (
	"math"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestNotification_MarkRead_OnlyTheUsersUnreadRows confirms the batch update changes the listed rows that
// belong to the User and are unread, and nothing else, even when the list names another User's row
func TestNotification_MarkRead_OnlyTheUsersUnreadRows(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &Notification{}

	alice := primitive.NewObjectID()
	mallory := primitive.NewObjectID()

	save := func(userID primitive.ObjectID, readDate int64) primitive.ObjectID {
		notification := model.NewNotification()
		notification.UserID = userID
		notification.Type = model.NotificationTypeDirect
		notification.ReadDate = readDate
		require.NoError(t, session.Collection("Notification").Save(&notification, "test"))
		return notification.NotificationID
	}

	mine := save(alice, math.MaxInt64)
	alsoMine := save(alice, math.MaxInt64)
	alreadyRead := save(alice, 50)
	notListed := save(alice, math.MaxInt64)
	theirs := save(mallory, math.MaxInt64)

	load := func(id primitive.ObjectID) model.Notification {
		result := model.NewNotification()
		require.NoError(t, session.Collection("Notification").Load(exp.Equal("_id", id), &result))
		return result
	}

	require.NoError(t, service.MarkRead(session, alice, []primitive.ObjectID{mine, alsoMine, alreadyRead, theirs}, 1234))

	require.Equal(t, int64(1234), load(mine).ReadDate)
	require.Equal(t, int64(1234), load(alsoMine).ReadDate)
	require.Equal(t, int64(50), load(alreadyRead).ReadDate, "an earlier read date is kept")
	require.True(t, load(notListed).NotRead(), "a row that was not listed is untouched")
	require.True(t, load(theirs).NotRead(), "another User's row is untouched")

	// Nothing to do is not an error, and a missing User changes nothing
	require.NoError(t, service.MarkRead(session, alice, nil, 1))
	require.NoError(t, service.MarkRead(session, primitive.NilObjectID, []primitive.ObjectID{notListed}, 1))
	require.True(t, load(notListed).NotRead())
}
