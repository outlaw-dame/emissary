package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestIsSameServer covers the spellings that could make a foreign actor look local, or the reverse.  A mistake in
// the first direction is the dangerous one, so those rows must all be false.
func TestIsSameServer(t *testing.T) {

	const host = "https://local.example"

	for _, actor := range []string{
		"https://local.example/@a",
		"https://LOCAL.Example/@a",
		"HTTPS://local.example/@a",
		"https://local.example:443/@a",
		"https://local.example/",
		"https://user:pass@local.example/@a",
	} {
		require.True(t, isSameServer(actor, host), actor)
	}

	for _, actor := range []string{
		"",
		"   ",
		"/@a",
		"local.example/@a",
		"//local.example/@a",
		"ftp://local.example/@a",
		"file://local.example/@a",
		"https://",
		"https://:443/@a",
		"https://local.example:8443/@a",
		"https://local.example:0/@a",
		"https://local.example:/@a%zz",
		"https://other.example/@a",
		"https://local.example.evil.example/@a",
		"https://evil.example/@a#@local.example",
		"https://evil.example/?x=@local.example",
		"https://local.example@evil.example/@a",
		"https://local.example:443@evil.example/@a",
		"https://evil.example\\@local.example/@a",
		"https://[::1]/@a",
		"https://local.example.:8080/@a",
		"https://local.example./@a",
		"https://local.example%00.evil.example/@a",
	} {
		require.False(t, isSameServer(actor, host), actor)
	}

	// An unusable own host matches nothing, not even another unusable value
	for _, own := range []string{"", "local.example", "://", "ftp://local.example"} {
		require.False(t, isSameServer("", own), "empty actor, own host %q", own)
		require.False(t, isSameServer(own, own), "own host %q", own)
	}
}

// TestIsSameServer_IPv6AndPorts checks bracketed addresses and a development port on a literal address
func TestIsSameServer_IPv6AndPorts(t *testing.T) {

	require.True(t, isSameServer("http://[::1]:8080/@a", "http://[::1]:8080"))
	require.False(t, isSameServer("http://[::1]:8081/@a", "http://[::1]:8080"))
	require.False(t, isSameServer("http://[::2]:8080/@a", "http://[::1]:8080"))
	require.True(t, isSameServer("http://[::1]/@a", "http://[::1]:80"))
	require.True(t, isSameServer("https://[2001:DB8::1]/@a", "https://[2001:db8::1]:443"))
	require.False(t, isSameServer("http://127.0.0.1:8080/@a", "http://localhost:8080"), "different names are different servers")
}
