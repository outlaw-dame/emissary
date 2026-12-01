package handler

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// TestCheckoutNextURL pins where a buyer lands after a purchase: back on the page they came from,
// on this website only, or on their guest profile when there is no page.
func TestCheckoutNextURL(t *testing.T) {

	samples := map[string]string{
		"":                                   "/@guest",
		"https://example.com/@writer/essay":  "/@writer/essay",
		"/@writer/essay?tab=1":               "/@writer/essay?tab=1",
		"https://evil.example/phish":         "/phish",
		"//evil.example/phish":               "/phish",
		"/signin?next=https://evil.example/": "/",
	}

	for input, expected := range samples {
		require.Equal(t, expected, checkoutNextURL(input), "input: %q", input)
	}
}

// TestGuestCodeNextURL pins where a guest code sends its holder: the path it carries, on this
// website only, or the guest profile when it carries none.
func TestGuestCodeNextURL(t *testing.T) {

	require.Equal(t, "/@guest", guestCodeNextURL(jwt.MapClaims{}))
	require.Equal(t, "/@guest", guestCodeNextURL(jwt.MapClaims{"N": ""}))
	require.Equal(t, "/@writer/essay", guestCodeNextURL(jwt.MapClaims{"N": "/@writer/essay"}))
	require.Equal(t, "/phish", guestCodeNextURL(jwt.MapClaims{"N": "https://evil.example/phish"}))
}
