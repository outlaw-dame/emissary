package server

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// ServesHostname is what the media rewriter uses to decide that a picture is already on this server.
// A hosted domain counts, and so does any one-label subdomain of it (the check does not look for the
// user, the same as the router).  Anything else does not, including a subdomain of a stranger.
func TestServesHostname(t *testing.T) {

	factory, domainConfig := newLiveDomainCore(t)
	startLiveDomain(t, factory, domainConfig)

	host := domainConfig.Hostname

	require.True(t, factory.ServesHostname(host))
	require.True(t, factory.ServesHostname("WWW."+host+":8443"), "case, www and port are ignored")
	require.True(t, factory.ServesHostname("anyone."+host), "a personalized subdomain, whether or not the user exists")

	require.False(t, factory.ServesHostname("other.example.net"))
	require.False(t, factory.ServesHostname("anyone."+"other.example.net"))
	require.False(t, factory.ServesHostname("x.y."+host+".evil.example"))
	require.False(t, factory.ServesHostname(""))
	require.False(t, factory.ServesHostname("localhost"))
}

// The media proxy signer is the single switch: both the route and the address rewriter ask for it, so a
// domain that turns the proxy off gets neither.  Turning it back on restores both.
func TestMediaProxySigner_FollowsTheDomainSetting(t *testing.T) {

	factory, domainConfig := newLiveDomainCore(t)
	domain := startLiveDomain(t, factory, domainConfig)

	save := func(direct bool) {
		session, cancel, err := domain.Session(10 * time.Second)
		require.NoError(t, err)
		defer cancel()

		writable := model.NewWritableDomain()
		require.NoError(t, domain.Domain().Load(session, &writable))
		writable.DirectRemoteMedia = direct
		require.NoError(t, domain.Domain().Save(session, &writable, "test"))
	}

	// On by default
	signer, err := domain.MediaProxySigner()
	require.NoError(t, err)
	require.NotNil(t, signer)

	save(true)

	signer, err = domain.MediaProxySigner()
	require.Error(t, err)
	require.Nil(t, signer)

	save(false)

	signer, err = domain.MediaProxySigner()
	require.NoError(t, err)
	require.NotNil(t, signer)
}
