package activitypub_search

import (
	"math"
	"net/http"

	"github.com/EmissarySocial/emissary/handler/activitypub"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/convert"
	"github.com/benpate/rosetta/slice"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetOutboxCollection serves the outbox of the actor that represents a saved SearchQuery
func GetOutboxCollection(ctx *steranko.Context, factory *service.Factory, session data.Session, searchQuery *model.SearchQuery) error {

	const location = "handler.activitypub_search.GetOutboxCollection"

	searchQueryService := factory.SearchQuery()
	actorID := searchQueryService.ActivityPubURL(searchQuery.SearchQueryID)
	outboxURL := searchQueryService.ActivityPubOutboxURL(searchQuery.SearchQueryID)

	// If the request is for the collection itself, then return a summary and the URL of the first page
	publishDateString := ctx.QueryParam("publishDate")

	if publishDateString == "" {
		ctx.Response().Header().Set("Content-Type", vocab.ContentTypeActivityPub)
		result := activitypub.Collection(outboxURL)
		return ctx.JSON(http.StatusOK, result)
	}

	// Fall through means that we're looking for a specific page of the collection
	publishedDate := convert.Int64Default(publishDateString, math.MaxInt64)
	pageID := fullURL(factory, ctx)
	pageSize := 60

	// Retrieve a page of messages from the database

	criteria := searchQuery.Expression()
	criteria = criteria.AndLessThan("createDate", publishedDate)

	searchResultService := factory.SearchResult()
	results, err := searchResultService.Query(session, criteria, option.SortDesc("createDate"), option.MaxRows(60))

	if err != nil {
		return derp.Wrap(err, location, "Retrieving search results")
	}

	// RULE: never serve a post whose author does not consent to search now (FEP-5feb), even if a
	// racing save wrote its row back.  One query for the page's authors.
	consenting, err := searchResultService.FilterConsenting(session, results)

	if err != nil {
		return derp.Wrap(err, location, "Checking authors' search consent")
	}

	activities := slice.Map(results, withholdUnlisted(consenting, mapSearchResult(actorID)))

	// Return results as an OrderedCollectionPage
	ctx.Response().Header().Set("Content-Type", vocab.ContentTypeActivityPub)
	result := activitypub.CollectionPage(pageID, outboxURL, pageSize, activities)
	return ctx.JSON(http.StatusOK, result)
}

// GetOutboxMessage serves a single Announce activity from a SearchQuery actor's outbox
func GetOutboxMessage(ctx *steranko.Context, factory *service.Factory, session data.Session, searchQuery *model.SearchQuery) error {

	const location = "handler.activitypub_domain.GetOutboxMessage"

	// Collect the messageID from the URL path
	searchResultToken := ctx.Param("searchResultId")
	searchResultID, err := primitive.ObjectIDFromHex(searchResultToken)

	if err != nil {
		return derp.Wrap(err, location, "SearchResultID must be a valid ObjectID", searchResultToken, derp.WithNotFound())
	}

	// Load the SearchResult from the database
	searchResultService := factory.SearchResult()
	searchResult := model.NewSearchResult()

	if err := searchResultService.LoadByID(session, searchResultID, &searchResult); err != nil {
		return derp.Wrap(err, location, "Loading SearchResult", searchResultID)
	}

	// RULE: a post whose author does not consent to search now is served as if it did not exist
	consents, err := searchResultService.AuthorConsents(session, &searchResult)

	if err != nil {
		return derp.Wrap(err, location, "Checking author's search consent", searchResultID)
	}

	if !consents {
		return derp.NotFound(location, "SearchResult not found", searchResultID)
	}

	searchQueryService := factory.SearchQuery()
	actorID := searchQueryService.ActivityPubURL(searchQuery.SearchQueryID)
	jsonld := mapSearchResult(actorID)(searchResult)

	// Return the SearchResult as a JSON-LD document
	ctx.Response().Header().Set("Content-Type", vocab.ContentTypeActivityPub)
	return ctx.JSON(http.StatusOK, jsonld)
}

// withholdUnlisted wraps a renderer so that a row missing from the allowed list renders as an item
// with no `id`, which CollectionPage omits, but with its `published` date, which CollectionPage pages
// from.  Dropping the row instead would end the collection at the page that held it.
func withholdUnlisted(allowed []model.SearchResult, render func(model.SearchResult) model.JSONLD) func(model.SearchResult) model.JSONLD {

	visible := make(map[primitive.ObjectID]bool, len(allowed))

	for index := range allowed {
		visible[allowed[index].SearchResultID] = true
	}

	return func(r model.SearchResult) model.JSONLD {

		if !visible[r.SearchResultID] {
			return model.JSONLD{vocab.PropertyPublished: r.CreateDate}
		}

		return render(r)
	}
}

// mapSearchResult returns a function that renders a SearchResult as an Announce activity by the named Actor
func mapSearchResult(actorID string) func(r model.SearchResult) model.JSONLD {

	return func(r model.SearchResult) model.JSONLD {

		return model.JSONLD{
			vocab.AtContext:         vocab.ContextTypeActivityStreams,
			vocab.PropertyID:        actorID + "/pub/outbox/" + r.SearchResultID.Hex(),
			vocab.PropertyActor:     actorID,
			vocab.PropertyType:      vocab.ActivityTypeAnnounce,
			vocab.PropertyObject:    r.URL,
			vocab.PropertyPublished: r.CreateDate,
		}
	}
}
