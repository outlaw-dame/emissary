package build

import (
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Robots headers that a page carries when its author refuses indexing or AI training
const (
	headerXRobotsTag   = "X-Robots-Tag"
	headerContentUsage = "Content-Usage"
)

// robotsSignaller is every builder: Common supplies both methods, and the builders whose pages belong to a
// User (Outbox, Stream) or must never be indexed (Theme) override them.
type robotsSignaller interface {
	RobotsDirectives() string
	ContentUsage() string
}

// setRobotsHeaders writes the page's X-Robots-Tag and Content-Usage headers (draft-ietf-aipref-attach),
// the same signals includes-head writes as a robots meta tag.  Each is left out when it is empty.
func setRobotsHeaders(header http.Header, builder Builder) {

	signaller, ok := builder.(robotsSignaller)

	if !ok {
		return
	}

	if directives := signaller.RobotsDirectives(); directives != "" {
		header.Set(headerXRobotsTag, directives)
	}

	if contentUsage := signaller.ContentUsage(); contentUsage != "" {
		header.Set(headerContentUsage, contentUsage)
	}
}

// RobotsDirectives returns the robots directives for this page, which includes-head writes as
// `<meta name="robots">` and AsHTML as an X-Robots-Tag header.  Common pages refuse nothing; builders whose
// pages belong to a User, or must never be indexed, override it.
func (w Common) RobotsDirectives() string {
	return ""
}

// ContentUsage returns the Content-Usage header value for this page (draft-ietf-aipref-attach), or empty
func (w Common) ContentUsage() string {
	return ""
}

// CanOfferPrivacyOptOut returns TRUE when a form should offer the signed-in User the FEP-5e53 "do not sell
// or share" setting (SPC): their browser sends Global Privacy Control (Sec-GPC: 1), or they have already
// turned it on, so they can always turn it off again.  It is offered only then, because the setting
// repeats a signal the person's own browser already sends.
func (w Common) CanOfferPrivacyOptOut() bool {

	if w.ClientPrivacyControl() == "1" {
		return true
	}

	if user, err := w.getUser(); err == nil {
		return user.PrivacyOptOut
	}

	return false
}

// RobotsDirectives returns "noindex": these pages are never indexed
func (w Theme) RobotsDirectives() string {
	return model.RobotsNoIndex
}

// RobotsDirectives returns the profile owner's robots directives: "noindex" unless they consent to search,
// and "noai, noimageai" unless they allow AI training
func (w Outbox) RobotsDirectives() string {
	return w._user.RobotsDirectives()
}

// ContentUsage returns "train-ai=n" unless the profile owner allows AI training
func (w Outbox) ContentUsage() string {
	return w._user.ContentUsage()
}

// RobotsDirectives returns this Stream page's robots directives: "noindex" unless IsIndexable, and for one
// of a User's own posts "noai, noimageai" unless its author allows AI training.  A website page is not held
// to any User's AI setting; robots.txt speaks for the whole site.
func (w Stream) RobotsDirectives() string {
	directives, _ := streamRobots(w._stream, w.loadAuthor)
	return directives
}

// ContentUsage returns "train-ai=n" for one of a User's own posts whose author does not allow AI training
func (w Stream) ContentUsage() string {
	_, contentUsage := streamRobots(w._stream, w.loadAuthor)
	return contentUsage
}

// loadAuthor loads a User for the Stream builder
func (w Stream) loadAuthor(userID primitive.ObjectID, author *model.User) error {
	return w._factory.User().LoadByID(w._session, userID, author)
}

// streamRobots returns the robots directives and Content-Usage value of a Stream page.  A website page is
// judged by publication and sharing alone and loads nobody.  An author who cannot be loaded fails closed.
func streamRobots(stream *model.Stream, loadAuthor func(primitive.ObjectID, *model.User) error) (string, string) {

	authorID := model.StreamSearchAuthor(stream)

	if authorID.IsZero() {
		return model.RobotsDirectives(model.StreamIsSearchable(stream, nil), true), ""
	}

	author := model.NewUser()

	if err := loadAuthor(authorID, &author); err != nil {

		if !derp.IsNotFound(err) {
			derp.Report(derp.Wrap(err, "build.Stream.RobotsDirectives", "Loading author", stream.StreamID, authorID))
		}

		return model.RobotsDirectives(false, false), model.ContentUsage(false)
	}

	return model.RobotsDirectives(model.StreamIsSearchable(stream, &author), author.AllowAITraining), author.ContentUsage()
}
