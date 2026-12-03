package model

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

func TestDomain_DiscoverySources(t *testing.T) {

	domain := NewDomain()
	require.Equal(t, DiscoverySourcesDefault(), domain.DiscoverySources())

	// fedidevs.com is a repository of packs, read by default like every other source (Damon, 2026-12-03)
	require.Contains(t, domain.DiscoverySources(), DiscoverySourceFediDevs)
	require.Equal(t, DiscoverySourceNames(), DiscoverySourcesDefault())

	// An explicit list still governs it, as it governs every source: named, it is read...
	domain.Data = mapof.String{DomainDataDiscoverySources: "fedidevs,inkwell"}
	require.Equal(t, []string{DiscoverySourceInkwell, DiscoverySourceFediDevs}, domain.DiscoverySources())

	// ...and left out of a list, it is not
	domain.Data = mapof.String{DomainDataDiscoverySources: "fedidb,directory"}
	require.NotContains(t, domain.DiscoverySources(), DiscoverySourceFediDevs)

	domain.Data = mapof.String{DomainDataDiscoverySources: " None "}
	require.Empty(t, domain.DiscoverySources())

	// Known names only, in the scheduled order, each once
	domain.Data = mapof.String{DomainDataDiscoverySources: "castopod, FediDB,unknown,fedidb"}
	require.Equal(t, []string{DiscoverySourceFediDB, DiscoverySourceCastopod}, domain.DiscoverySources())
}

func TestDomain_DiscoveryDirectoryHosts(t *testing.T) {

	domain := NewDomain()
	require.Equal(t, []string{"mastodon.social"}, domain.DiscoveryDirectoryHosts())

	domain.Data = mapof.String{DomainDataDiscoveryDirectoryHosts: "A.example, b.example,a.example,,c.example,d.example,e.example"}
	require.Equal(t, []string{"a.example", "b.example", "c.example", "d.example"}, domain.DiscoveryDirectoryHosts())
}
