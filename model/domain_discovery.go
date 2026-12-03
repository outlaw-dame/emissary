package model

import (
	"slices"
	"strings"
)

// DomainDataDiscoverySources is the Domain.Data key listing the sources (comma-separated names) that suggest
// accounts to recommend.  Empty means every source in DiscoverySourcesDefault (all but the opt-in ones);
// DomainDiscoveryNone turns discovery off.
const DomainDataDiscoverySources = "discoverySources"

// DomainDiscoveryNone switches discovery off
const DomainDiscoveryNone = "none"

// DomainDataDiscoveryDirectoryHosts is the Domain.Data key listing the Mastodon-compatible servers (Mastodon,
// Hometown, and forks) whose profile directories are read.  Empty means DomainDefaultDiscoveryDirectoryHosts.
const DomainDataDiscoveryDirectoryHosts = "discoveryDirectoryHosts"

// DomainDefaultDiscoveryDirectoryHosts are the profile directories read when a Domain names none
const DomainDefaultDiscoveryDirectoryHosts = "mastodon.social"

// domainMaxDiscoveryDirectoryHosts bounds how many profile directories one Domain reads
const domainMaxDiscoveryDirectoryHosts = 4

// Discovery sources.  Each suggests accounts; none can vouch for one, because the actor's own document
// decides (see RemoteProfile).
const (
	DiscoverySourceFediDB      = "fedidb"      // FediDB's popular accounts (CC BY 4.0)
	DiscoverySourceDirectory   = "directory"   // Mastodon-compatible profile directories (/api/v1/directory)
	DiscoverySourcePeerTube    = "peertube"    // Local channels of the PeerTube instances JoinPeerTube lists
	DiscoverySourceOwncast     = "owncast"     // The Owncast directory, which servers join by opting in
	DiscoverySourceWriteFreely = "writefreely" // Public blogs in the Reader of the WriteFreely instances writefreely.org lists
	DiscoverySourceCastopod    = "castopod"    // The Castopod podcast index
	DiscoverySourceMicroblog   = "microblog"   // Micro.blog's Discover feed
	DiscoverySourceInkwell     = "inkwell"     // inkwell.social's sitemap of writers
	DiscoverySourceFediDevs    = "fedidevs"    // fedidevs.com's starter packs (opt-in: read only when listed by name)
)

// DiscoverySourceNames returns every discovery source, in the order they are scheduled
func DiscoverySourceNames() []string {
	return []string{
		DiscoverySourceFediDB,
		DiscoverySourceDirectory,
		DiscoverySourcePeerTube,
		DiscoverySourceOwncast,
		DiscoverySourceWriteFreely,
		DiscoverySourceCastopod,
		DiscoverySourceMicroblog,
		DiscoverySourceInkwell,
		DiscoverySourceFediDevs,
	}
}

// discoverySourcesOptIn are the sources a Domain reads only when it names them in DomainDataDiscoverySources,
// never by default.  fedidevs.com states no licence for its data, so it stays off until its maintainer agrees.
var discoverySourcesOptIn = []string{DiscoverySourceFediDevs}

// DiscoverySourcesDefault returns the sources a Domain reads when it names none: every source but the
// opt-in ones
func DiscoverySourcesDefault() []string {

	result := make([]string, 0, len(DiscoverySourceNames()))

	for _, name := range DiscoverySourceNames() {
		if !slices.Contains(discoverySourcesOptIn, name) {
			result = append(result, name)
		}
	}

	return result
}

// DiscoverySources returns the discovery sources this Domain reads, in DiscoverySourceNames' order.  A name
// that is not a known source is ignored, and "none" turns discovery off.
func (domain Domain) DiscoverySources() []string {

	value := strings.ToLower(strings.TrimSpace(domain.Data[DomainDataDiscoverySources]))

	switch value {

	case "":
		return DiscoverySourcesDefault()

	case DomainDiscoveryNone:
		return []string{}
	}

	requested := strings.Split(value, ",")

	for index := range requested {
		requested[index] = strings.TrimSpace(requested[index])
	}

	result := make([]string, 0, len(requested))

	for _, name := range DiscoverySourceNames() {
		if slices.Contains(requested, name) {
			result = append(result, name)
		}
	}

	return result
}

// DiscoveryDirectoryHosts returns the Mastodon-compatible servers whose profile directories this Domain
// reads, at most domainMaxDiscoveryDirectoryHosts of them
func (domain Domain) DiscoveryDirectoryHosts() []string {

	value := strings.ToLower(strings.TrimSpace(domain.Data[DomainDataDiscoveryDirectoryHosts]))

	if value == "" {
		value = DomainDefaultDiscoveryDirectoryHosts
	}

	result := make([]string, 0, domainMaxDiscoveryDirectoryHosts)

	for _, host := range strings.Split(value, ",") {

		host = strings.TrimSpace(host)

		if (host == "") || slices.Contains(result, host) {
			continue
		}

		result = append(result, host)

		if len(result) == domainMaxDiscoveryDirectoryHosts {
			break
		}
	}

	return result
}
