package model

import (
	"strconv"
	"strings"
)

// DomainDataTagRelay is the Domain.Data key naming the relay that followed hashtags subscribe through.
// Empty means DomainDefaultTagRelay; DomainTagRelayNone turns relay subscriptions off.
const DomainDataTagRelay = "tagRelayHost"

// DomainDataTagBackfillHosts is the Domain.Data key listing the servers (comma-separated hostnames)
// whose public hashtag timelines fill a newly followed tag.  Empty means DomainDefaultTagBackfillHosts;
// DomainTagRelayNone turns backfill off.
const DomainDataTagBackfillHosts = "tagBackfillHosts"

// DomainDefaultTagRelay is buzzrelay's public instance
const DomainDefaultTagRelay = "relay.fedi.buzz"

// DomainDefaultTagBackfillHosts are large general-purpose servers whose hashtag timelines a newly
// followed tag is filled from.  Whether each still serves its tag timeline without sign-in is not
// verified here; one that refuses simply contributes nothing.
const DomainDefaultTagBackfillHosts = "mastodon.social,mastodon.online"

// DomainTagRelayNone switches off a Domain.Data setting that otherwise falls back to a default
const DomainTagRelayNone = "none"

// domainMaxTagBackfillHosts bounds how many servers one backfill asks
const domainMaxTagBackfillHosts = 4

// TagRelayHost returns the hostname of the relay that followed hashtags subscribe through, or ""
// when this Domain has switched relay subscriptions off
func (domain Domain) TagRelayHost() string {

	value := strings.ToLower(strings.TrimSpace(domain.Data[DomainDataTagRelay]))

	switch value {

	case "":
		return DomainDefaultTagRelay

	case DomainTagRelayNone:
		return ""
	}

	return value
}

// TagBackfillHosts returns the hostnames whose public hashtag timelines fill a newly followed tag,
// at most domainMaxTagBackfillHosts of them, or none when this Domain has switched backfill off
func (domain Domain) TagBackfillHosts() []string {

	value := strings.ToLower(strings.TrimSpace(domain.Data[DomainDataTagBackfillHosts]))

	switch value {

	case "":
		value = DomainDefaultTagBackfillHosts

	case DomainTagRelayNone:
		return []string{}
	}

	result := make([]string, 0, domainMaxTagBackfillHosts)

	for _, host := range strings.Split(value, ",") {

		host = strings.TrimSpace(host)

		if host == "" {
			continue
		}

		result = append(result, host)

		if len(result) == domainMaxTagBackfillHosts {
			break
		}
	}

	return result
}

// Settings for the saved Collection reader, all read from Domain.Data.  The reader is off unless
// DomainDataSavedCollectionReader says "on"; the other keys are optional and an unreadable or out of range
// value falls back to the default or the nearest bound, so a typo can never lift a limit.
const (
	DomainDataSavedCollectionReader     = "savedCollectionReader"     // "on" turns the reader on; anything else leaves it off
	DomainDataSavedCollectionMaxMembers = "savedCollectionMaxMembers" // Accounts read in one cycle, for the whole domain
	DomainDataSavedCollectionMaxPerHost = "savedCollectionMaxPerHost" // Accounts read in one cycle from any one remote server
	DomainDataSavedCollectionMaxPages   = "savedCollectionMaxPages"   // Outbox pages read per account
	DomainDataSavedCollectionMaxItems   = "savedCollectionMaxItems"   // Outbox items read per account
	DomainDataSavedCollectionMaxSaved   = "savedCollectionMaxSaved"   // Posts of one account stored for one User in one read
)

// Defaults and bounds of the saved Collection reader's limits
const (
	SavedCollectionReaderOn = "on"

	savedCollectionDefaultMaxMembers = 30
	savedCollectionLimitMaxMembers   = 200
	savedCollectionDefaultMaxPerHost = 5
	savedCollectionLimitMaxPerHost   = 20
	savedCollectionDefaultMaxPages   = 2
	savedCollectionLimitMaxPages     = 5
	savedCollectionDefaultMaxItems   = 20
	savedCollectionLimitMaxItems     = 50
	savedCollectionDefaultMaxSaved   = 10
	savedCollectionLimitMaxSaved     = 20
)

// SavedCollectionReaderSettings are the limits one domain runs the saved Collection reader under
type SavedCollectionReaderSettings struct {
	Enabled    bool // FALSE (the default) means the reader reads nothing and writes nothing
	MaxMembers int  // Accounts read in one cycle
	MaxPerHost int  // Accounts read in one cycle from any one remote server
	MaxPages   int  // Outbox pages read per account
	MaxItems   int  // Outbox items read per account
	MaxSaved   int  // Posts of one account stored for one User in one read, newest first, so a spammy account cannot flood a feed
}

// SavedCollectionReader returns the saved Collection reader's settings for this Domain
func (domain Domain) SavedCollectionReader() SavedCollectionReaderSettings {

	return SavedCollectionReaderSettings{
		Enabled:    strings.EqualFold(strings.TrimSpace(domain.Data[DomainDataSavedCollectionReader]), SavedCollectionReaderOn),
		MaxMembers: domainLimit(domain.Data[DomainDataSavedCollectionMaxMembers], savedCollectionDefaultMaxMembers, savedCollectionLimitMaxMembers),
		MaxPerHost: domainLimit(domain.Data[DomainDataSavedCollectionMaxPerHost], savedCollectionDefaultMaxPerHost, savedCollectionLimitMaxPerHost),
		MaxPages:   domainLimit(domain.Data[DomainDataSavedCollectionMaxPages], savedCollectionDefaultMaxPages, savedCollectionLimitMaxPages),
		MaxItems:   domainLimit(domain.Data[DomainDataSavedCollectionMaxItems], savedCollectionDefaultMaxItems, savedCollectionLimitMaxItems),
		MaxSaved:   domainLimit(domain.Data[DomainDataSavedCollectionMaxSaved], savedCollectionDefaultMaxSaved, savedCollectionLimitMaxSaved),
	}
}

// domainLimit reads a whole number from a Domain.Data value and holds it between 1 and the ceiling.  A value that
// is missing or not a number gives the default.
func domainLimit(value string, fallback int, ceiling int) int {

	number, err := strconv.Atoi(strings.TrimSpace(value))

	if err != nil {
		return fallback
	}

	if number < 1 {
		return 1
	}

	if number > ceiling {
		return ceiling
	}

	return number
}
