package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/vocab"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// newRecommendTestUser returns a public local User of the provided account type
func newRecommendTestUser(username string, accountType string) model.User {
	user := model.NewUser()
	user.Username = username
	user.DisplayName = username
	user.ProfileURL = "https://local.example/@" + username
	user.AccountType = accountType
	user.IsPublic = true
	user.IsIndexable = true
	return user
}

// TestCheckRecommendable pins who may be recommended, by whom
func TestCheckRecommendable(t *testing.T) {

	owner := newRecommendTestUser("paper", model.AccountTypeWriter)
	writer := newRecommendTestUser("writer", model.AccountTypeJournalist)

	local := func(user model.User) recommendTarget {
		return recommendTarget{ActorID: user.ActivityPubURL(), LocalUser: &user}
	}

	remote := func(profile *model.RemoteProfile) recommendTarget {
		return recommendTarget{ActorID: "https://remote.example/users/writer", Remote: profile}
	}

	yes, no := true, false

	// Allowed: a public local publication, and a remote account that has not refused (read or never read)
	require.NoError(t, checkRecommendable(&owner, local(writer)))
	require.NoError(t, checkRecommendable(&owner, remote(nil)))
	require.NoError(t, checkRecommendable(&owner, remote(&model.RemoteProfile{Discoverable: &yes})))

	// RULE: Only a publication keeps a list
	standard := newRecommendTestUser("reader", model.AccountTypeStandard)
	require.True(t, derp.IsForbidden(checkRecommendable(&standard, local(writer))))

	// RULE: Never itself
	require.True(t, derp.IsBadRequest(checkRecommendable(&owner, local(owner))))
	require.True(t, derp.IsBadRequest(checkRecommendable(&owner, recommendTarget{ActorID: owner.ActivityPubURL()})))

	// RULE: A local User who opted out, is private, or is not a publication
	optedOut := writer
	optedOut.NoRecommend = true
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, local(optedOut))))

	private := writer
	private.IsPublic = false
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, local(private))))

	// RULE: A local User who does not let search engines index them is refused, as a remote account that
	// publishes `indexable: false` is, and the reason says why
	notIndexable := writer
	notIndexable.IsIndexable = false
	err := checkRecommendable(&owner, local(notIndexable))
	require.True(t, derp.IsForbidden(err))
	require.Contains(t, err.Error(), "not included in search engines")
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, remote(&model.RemoteProfile{Indexable: &no}))))
	require.NoError(t, checkRecommendable(&owner, remote(&model.RemoteProfile{Indexable: &yes})))

	notPublication := newRecommendTestUser("someone", model.AccountTypeStandard)
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, local(notPublication))))

	// RULE: A remote account that published a refusal
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, remote(&model.RemoteProfile{Discoverable: &no}))))
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, remote(&model.RemoteProfile{CanFeature: &no}))))
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, remote(&model.RemoteProfile{IsOptedOut: true, OptOutMarkers: []string{"noindex"}}))))
	require.True(t, derp.IsForbidden(checkRecommendable(&owner, remote(&model.RemoteProfile{IsBot: true}))))
}

// TestVisibleRecommendations gives the owner every row, flagged, and everyone else only rows that are neither
// removed, refused, ineligible, nor unverified
func TestVisibleRecommendations(t *testing.T) {

	rows := []model.Recommendation{
		{RecommendationID: primitive.NewObjectID(), ActorID: "https://a.example/a", Rank: 1},
		{RecommendationID: primitive.NewObjectID(), ActorID: "https://b.example/b", Rank: 2, RemovedDate: 100},
		{RecommendationID: primitive.NewObjectID(), ActorID: "https://local.example/@c", Rank: 3},
		{RecommendationID: primitive.NewObjectID(), ActorID: "https://local.example/@d", Rank: 4},
		{RecommendationID: primitive.NewObjectID(), ActorID: "https://e.example/e", Rank: 5},
		{RecommendationID: primitive.NewObjectID(), ActorID: "https://f.example/f", Rank: 6},
	}

	actors := map[string]recommendedActor{
		"https://a.example/a":      {Name: "Ada", IconURL: "https://a.example/a.png"},
		"https://b.example/b":      {},
		"https://local.example/@c": {IsOptedOut: true},
		"https://local.example/@d": {IsIneligible: true},
		"https://e.example/e":      {IsUnverified: true},
		// f is missing: an account nothing is known about is unverified
	}

	owner := visibleRecommendations(rows, actors, true)
	require.Len(t, owner, 6)
	require.False(t, owner[0].IsHidden())
	require.Equal(t, "Ada", owner[0].ActorName)
	require.Equal(t, "https://a.example/a.png", owner[0].ActorIconURL)
	require.True(t, owner[1].IsRemoved())
	require.True(t, owner[2].IsOptedOut)
	require.True(t, owner[2].IsHidden())
	require.True(t, owner[3].IsIneligible)
	require.True(t, owner[3].IsHidden())

	// RULE: An unverified row is not hidden from the owner, who has nothing to act on yet, but nobody else sees it
	require.True(t, owner[4].IsUnverified)
	require.False(t, owner[4].IsHidden())
	require.False(t, owner[4].IsVisibleToOthers())
	require.True(t, owner[5].IsUnverified)

	visitor := visibleRecommendations(rows, actors, false)
	require.Len(t, visitor, 1)
	require.Equal(t, "https://a.example/a", visitor[0].ActorID)
}

// TestRecommendedActors_Local hides a local User from everyone but the owner when they refuse, go private, or
// stop being a publication, and reads their name and avatar from their own record
func TestRecommendedActors_Local(t *testing.T) {

	writer := newRecommendTestUser("writer", model.AccountTypeJournalist)
	writer.IconID = primitive.NewObjectID()

	actor := localRecommendedActor(&writer)
	require.False(t, actor.IsOptedOut)
	require.False(t, actor.IsIneligible)
	require.False(t, actor.IsUnverified)
	require.Equal(t, "writer", actor.Name)
	require.Equal(t, writer.ActivityPubIconURL(), actor.IconURL)

	optedOut := writer
	optedOut.NoRecommend = true
	require.True(t, localRecommendedActor(&optedOut).IsOptedOut)

	private := writer
	private.IsPublic = false
	require.True(t, localRecommendedActor(&private).IsOptedOut)

	// RULE: A User who does not let search engines index them is hidden, and flagged apart so the owner is told why
	notIndexable := writer
	notIndexable.IsIndexable = false
	require.True(t, localRecommendedActor(&notIndexable).IsNotIndexable)
	require.False(t, localRecommendedActor(&notIndexable).IsOptedOut)

	// RULE: The listing flags and the predicate that Add and the Collection reader use never disagree
	for _, noRecommend := range []bool{false, true} {
		for _, public := range []bool{false, true} {
			for _, indexable := range []bool{false, true} {

				user := writer
				user.NoRecommend, user.IsPublic, user.IsIndexable = noRecommend, public, indexable

				flags := localRecommendedActor(&user)
				require.Equal(t, user.RefusesRecommendation(), flags.IsOptedOut || flags.IsNotIndexable, "noRecommend=%v public=%v indexable=%v", noRecommend, public, indexable)

				item := model.RecommendationItem{IsOptedOut: flags.IsOptedOut, IsNotIndexable: flags.IsNotIndexable}
				require.Equal(t, user.RefusesRecommendation(), item.IsHidden())
			}
		}
	}

	// RULE: Only publications are recommended, so one that stops being a publication is hidden
	standard := writer
	standard.AccountType = model.AccountTypeStandard
	require.True(t, localRecommendedActor(&standard).IsIneligible)
	require.False(t, localRecommendedActor(&standard).IsOptedOut)
}

// TestRecommendationItem_HiddenReason tells the owner why a row is hidden, and says nothing for a row that shows
func TestRecommendationItem_HiddenReason(t *testing.T) {

	require.Equal(t, "", model.RecommendationItem{}.HiddenReason())
	require.Equal(t, "", model.RecommendationItem{IsUnverified: true}.HiddenReason(), "an unread account is not hidden from its owner")
	require.Contains(t, model.RecommendationItem{IsNotIndexable: true}.HiddenReason(), "not included in search engines")
	require.Contains(t, model.RecommendationItem{IsOptedOut: true}.HiddenReason(), "does not want to be recommended")
	require.Contains(t, model.RecommendationItem{IsIneligible: true}.HiddenReason(), "can no longer be recommended")
	require.Contains(t, model.RecommendationItem{Recommendation: model.Recommendation{RemovedDate: 5}}.HiddenReason(), "took itself off")

	// Every reason belongs to a row that is hidden, so the two cannot drift
	for _, item := range []model.RecommendationItem{{IsNotIndexable: true}, {IsOptedOut: true}, {IsIneligible: true}} {
		require.True(t, item.IsHidden())
		require.NotEmpty(t, item.HiddenReason())
	}
}

// TestRecommendedActors_Remote keeps a remote account away from everyone but the owner until its own actor has
// been read, so a refusal it publishes is known before anyone else sees it listed
func TestRecommendedActors_Remote(t *testing.T) {

	yes, no := true, false

	neverRead := model.RemoteProfile{ActorID: "https://remote.example/users/writer", Name: "From a directory"}
	require.True(t, remoteRecommendedActor(&neverRead).IsUnverified)

	read := model.RemoteProfile{ActorID: "https://remote.example/users/writer", Name: "Writer", IconURL: "https://remote.example/w.png", FetchedDate: 100, Discoverable: &yes}
	actor := remoteRecommendedActor(&read)
	require.False(t, actor.IsUnverified)
	require.False(t, actor.IsOptedOut)
	require.Equal(t, "Writer", actor.Name)
	require.Equal(t, "https://remote.example/w.png", actor.IconURL)

	refused := read
	refused.CanFeature = &no
	require.True(t, remoteRecommendedActor(&refused).IsOptedOut)
}

// TestSortRecommendations orders by rank, then by ID, because the database takes one sort key
func TestSortRecommendations(t *testing.T) {

	first, second, third := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	rows := []model.Recommendation{
		{RecommendationID: third, Rank: 2},
		{RecommendationID: second, Rank: 1},
		{RecommendationID: first, Rank: 1},
	}

	sortRecommendations(rows)

	require.Equal(t, []primitive.ObjectID{first, second, third}, []primitive.ObjectID{rows[0].RecommendationID, rows[1].RecommendationID, rows[2].RecommendationID})
	require.Equal(t, 3, nextRecommendationRank(rows))
	require.Equal(t, 1, nextRecommendationRank(nil))
}

// TestReorderRecommendations puts the named rows first, ignores foreign and repeated IDs, keeps the rest in
// order, and writes only the ranks that change
func TestReorderRecommendations(t *testing.T) {

	a, b, c := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	foreign := primitive.NewObjectID()

	rows := []model.Recommendation{
		{RecommendationID: a, Rank: 1},
		{RecommendationID: b, Rank: 2},
		{RecommendationID: c, Rank: 3},
	}

	// c to the top; a and b keep their order after it
	require.Equal(t,
		map[primitive.ObjectID]int{c: 1, a: 2, b: 3},
		reorderRecommendations(rows, []primitive.ObjectID{c, foreign, c}),
	)

	// The current order changes nothing
	require.Empty(t, reorderRecommendations(rows, []primitive.ObjectID{a, b, c}))

	// Tied or unset ranks are numbered 1 to n
	tied := []model.Recommendation{{RecommendationID: a}, {RecommendationID: b}}
	require.Equal(t, map[primitive.ObjectID]int{a: 1, b: 2}, reorderRecommendations(tied, nil))
}

// TestIsActorURL accepts only absolute http(s) URLs
func TestIsActorURL(t *testing.T) {
	require.True(t, isActorURL("https://remote.example/users/writer"))
	require.True(t, isActorURL("http://localhost:8080/@writer"))
	require.False(t, isActorURL("@writer@remote.example"))
	require.False(t, isActorURL("javascript:alert(1)"))
	require.False(t, isActorURL("/@writer"))
	require.False(t, isActorURL(""))
}

// TestRecommendation_IsLocal compares hostnames only, in any case
func TestRecommendation_IsLocal(t *testing.T) {
	service := Recommendation{host: "https://Local.Example"}
	require.True(t, service.isLocal("https://local.example/@writer"))
	require.False(t, service.isLocal("https://remote.example/@writer"))
}

// TestRecommendation_IsLocal_Port keeps two servers on one machine apart.  The old check compared hostnames only, so
// an actor on localhost:8081 counted as local to the server on localhost:8080.
func TestRecommendation_IsLocal_Port(t *testing.T) {

	dev := Recommendation{host: "http://localhost:8080"}
	require.True(t, dev.isLocal("http://localhost:8080/@writer"))
	require.False(t, dev.isLocal("http://localhost:8081/@writer"), "another port is another server")
	require.False(t, dev.isLocal("http://localhost/@writer"), "no port is port 80")

	production := Recommendation{host: "https://local.example"}
	require.True(t, production.isLocal("https://local.example/@writer"))
	require.True(t, production.isLocal("https://local.example:443/@writer"), "the default port is no port")
	require.False(t, production.isLocal("https://local.example:8443/@writer"))
	require.False(t, production.isLocal("javascript://local.example/%0aalert(1)"))
	require.False(t, production.isLocal(""))
}

// TestNotifyRecommend_Notification builds the RECOMMEND notification from the publication, without reading the
// network: the actor is the publication, the object is its profile, and the activity id is stable per owner
// and recipient, so deleting and adding the same account again finds the same Notification
func TestNotifyRecommend_Notification(t *testing.T) {

	const host = "https://local.example"

	owner := newRecommendTestUser("paper", model.AccountTypeWriter)
	owner.UserID = primitive.NewObjectID()
	owner.DisplayName = "The Paper"
	owner.RecommendsName = "<b>Who we read</b>"
	recipient := newRecommendTestUser("writer", model.AccountTypeJournalist)
	recipient.UserID = primitive.NewObjectID()

	activity := recommendActivity(host, &recipient, &owner)

	require.Equal(t, vocab.ActivityTypeAdd, activity.Type())
	require.Equal(t, owner.ActivityPubURL(), activity.ActorID())
	require.Equal(t, host+"/@"+owner.UserID.Hex()+"/recommends/"+recipient.UserID.Hex(), activity.ID())

	// RULE: The id names the pair, never a row, and does not follow a username change
	require.Equal(t, activity.ID(), recommendActivityID(host, owner.UserID, recipient.UserID))
	renamed := owner
	renamed.Username = "newspaper"
	renamed.ProfileURL = host + "/@newspaper"
	require.Equal(t, activity.ID(), recommendActivity(host, &recipient, &renamed).ID())

	// Another recipient, or another publication, is another notification
	other := newRecommendTestUser("other", model.AccountTypeJournalist)
	other.UserID = primitive.NewObjectID()
	require.NotEqual(t, activity.ID(), recommendActivity(host, &other, &owner).ID())
	require.NotEqual(t, activity.ID(), recommendActivityID(host, recipient.UserID, owner.UserID))

	// The notification is judged by the publication's rule keys, and the bare object contributes nothing
	keys := notificationMatchKeys(activity)
	require.Contains(t, keys, "ACTOR:"+owner.ActivityPubURL())
	require.NotContains(t, keys, "ACTOR:"+recipient.ActivityPubURL())

	service := Notification{}
	notification := service.newNotification(&recipient, model.NotificationTypeRecommend, activity)

	require.Equal(t, recipient.UserID, notification.UserID)
	require.Equal(t, model.NotificationTypeRecommend, notification.Type)
	require.Equal(t, "The Paper", notification.Actor.Name)
	require.Equal(t, owner.ActivityPubURL(), notification.Actor.ProfileURL)
	require.Equal(t, activity.ID(), notification.ActivityID)
	require.Equal(t, []string{model.NotificationChannelRecommend}, notification.Channels())

	require.Equal(t, "Who we read", plainText(recommendsName(&owner)))
	require.Equal(t, "Recommends", recommendsName(&recipient))
}
