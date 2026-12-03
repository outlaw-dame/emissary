package model

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

func TestDomain_DiscoverySources(t *testing.T) {

	domain := NewDomain()
	require.Equal(t, DiscoverySourcesDefault(), domain.DiscoverySources())

	// fedidevs.com is opt-in: never read by default, read when named
	require.NotContains(t, domain.DiscoverySources(), DiscoverySourceFediDevs)
	require.Contains(t, DiscoverySourceNames(), DiscoverySourceFediDevs)
	require.Len(t, DiscoverySourcesDefault(), len(DiscoverySourceNames())-1)

	domain.Data = mapof.String{DomainDataDiscoverySources: "fedidevs,inkwell"}
	require.Equal(t, []string{DiscoverySourceInkwell, DiscoverySourceFediDevs}, domain.DiscoverySources())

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
