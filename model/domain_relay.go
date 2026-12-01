package model

import (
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
