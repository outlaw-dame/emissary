package activitypub_user

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
)

// inbox_FeatureConsent handles the FEP-7aa9 consent activities before the inbox stores or routes anything: a
// FeatureRequest for this User, the Accept or Reject of a FeatureRequest this User's Recommends list sent, and the
// Delete that revokes a FeatureAuthorization a row of that list holds.  It returns TRUE when the activity was one
// of these, and is then done with it.
//
// They are handled here, and not through the hannibal router, because the router and inbox_SaveActivity both load a
// bare-string object to learn its type, and every one of these names its object by URL: a FeatureRequest names
// this User's own actor, and Mastodon's Accept names our FeatureRequest.  Each would be an HTTP fetch inside the
// sender's request (see "An inbox handler never fetches from another server" in handler/AGENTS.md).  Nothing here
// loads anything: each kind is recognized from the activity's own type and its object's id, and the one fetch the
// protocol needs (the authorization an Accept names) runs in a post-commit task.  They are protocol messages, so
// none is kept in the inbox.
//
// Each has already passed the receive funnel: the signature is verified, the sender's rules are applied (a sender
// the User blocked was refused there, so none of these sees one), and the activity's id is on the signing actor's
// origin.  The services bind everything else to that signing actor.
func inbox_FeatureConsent(context Context, activity streams.Document) (bool, error) {

	const location = "handler.activitypub_user.inbox_FeatureConsent"

	switch activity.Type() {

	case model.ActivityTypeFeatureRequest:

		if err := context.factory.FeatureAuthorization().ReceiveRequest(context.session, context.user, activity); err != nil {
			return true, derp.Wrap(err, location, "Answering FeatureRequest")
		}

		return true, nil

	case vocab.ActivityTypeAccept:

		if !service.IsFeatureRequestID(context.user, activity.Object().ID()) {
			return false, nil
		}

		if err := context.factory.Recommendation().ReceiveFeatureAccept(context.session, context.user, activity); err != nil {
			return true, derp.Wrap(err, location, "Receiving Accept of a FeatureRequest")
		}

		return true, nil

	case vocab.ActivityTypeReject:

		if !service.IsFeatureRequestID(context.user, activity.Object().ID()) {
			return false, nil
		}

		if err := context.factory.Recommendation().ReceiveFeatureReject(context.session, context.user, activity); err != nil {
			return true, derp.Wrap(err, location, "Receiving Reject of a FeatureRequest")
		}

		return true, nil

	case vocab.ActivityTypeDelete:

		isRevocation, err := context.factory.Recommendation().IsFeatureRevocation(context.session, context.user, activity)

		if err != nil {
			return true, derp.Wrap(err, location, "Recognizing a revoked FeatureAuthorization")
		}

		if !isRevocation {
			return false, nil
		}

		if err := context.factory.Recommendation().ReceiveFeatureRevocation(context.session, context.user, activity); err != nil {
			return true, derp.Wrap(err, location, "Receiving a revoked FeatureAuthorization")
		}

		return true, nil
	}

	return false, nil
}
