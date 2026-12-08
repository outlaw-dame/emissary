package service

import (
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// appendConversationLog adds an entry to the User's ConversationLog, the durable stream behind
// /@me/streams/conversations, so an open conversation view refreshes when the User's direct messages change,
// on whichever server the change was made.  Every service that changes them calls this one function.
//
// Post-commit, so a view that refreshes on the entry finds the change saved.  Inline, so the entry (and every
// server's change watcher with it) follows the commit without waiting for a queue worker.  A failed append
// costs only the live refresh: the change itself is saved, and the next page load shows it.
func appendConversationLog(session data.Session, tasks *queue.Queue, host string, userID primitive.ObjectID) {

	if userID.IsZero() {
		return
	}

	postcommit.Publish(session, tasks, "AppendConversationLog", mapof.Any{
		"hostname": uri.Hostname(host),
		"userId":   userID.Hex(),
	}, queue.WithInline())
}
