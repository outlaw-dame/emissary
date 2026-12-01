package convert

// StreamFeedFields returns the database columns that StreamToGorillaFeed and StreamToJsonFeed read.
// A field added to either converter must be added here, or feeds will show it empty.
func StreamFeedFields() []string {

	// "content.html" skips the raw source, which is often as large as the HTML
	// "data.enclosureUrl" and "data.enclosureType" are a podcast episode's audio (enclosure.go)
	// "contentRestricted.html" only tells a converter that a paywall exists, so the item links to the
	// rest (Stream.PublishedContentHTML); no converter ever writes it into a feed
	return []string{"url", "token", "label", "summary", "iconUrl", "attributedTo", "content.html", "contentRestricted.html", "publishDate", "updateDate", "data.enclosureUrl", "data.enclosureType"}
}
