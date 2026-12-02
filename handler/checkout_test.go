package handler

import (
	"strings"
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

// TestCheckoutCompleteURL marks the page a buyer lands on after paying, keeping its own query and fragment,
// and never turns a path into an address on another website
func TestCheckoutCompleteURL(t *testing.T) {

	samples := map[string]string{
		"/@guest":                     "/@guest?checkout=complete",
		"/@writer/essay":              "/@writer/essay?checkout=complete",
		"/@writer?tab=abc&tag=cities": "/@writer?checkout=complete&tab=abc&tag=cities",
		"/@writer/essay#comments":     "/@writer/essay?checkout=complete#comments",
		"/@writer?checkout=cancelled": "/@writer?checkout=complete",
		"/@writer/a%20b":              "/@writer/a%20b?checkout=complete",
		"https://evil.example/phish":  "https://evil.example/phish", // never reached: checkoutNextURL makes a path first
		"//evil.example/phish":        "//evil.example/phish",
		"phish":                       "phish",
	}

	for input, expected := range samples {
		require.Equal(t, expected, checkoutCompleteURL(input), "input: %q", input)
	}

	// The success redirect, built as GetCheckoutResponse builds it, always carries the mark
	for _, returnParam := range []string{"", "/@writer/essay", "https://example.com/@writer?tab=1", "//evil.example/phish"} {
		next := checkoutCompleteURL(checkoutNextURL(returnParam))
		require.Contains(t, next, "checkout=complete", "return: %q", returnParam)
		require.True(t, strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//"), "a path on this website: %q", next)
	}
}

// TestCheckoutReturnURL keeps the mark off the address Stripe also uses as its cancel_url, so a buyer who
// cancels is never welcomed as if they had paid
func TestCheckoutReturnURL(t *testing.T) {

	const host = "https://local.example"

	require.Equal(t, "https://local.example/@writer/essay", checkoutReturnURL(host, "/@writer/essay"))
	require.Equal(t, "https://local.example/@writer?tab=1", checkoutReturnURL(host, "https://evil.example/@writer?tab=1"))
	require.Equal(t, "https://local.example/", checkoutReturnURL(host, ""))

	for _, returnParam := range []string{"", "/@writer/essay", "/@writer?tab=abc", "https://example.com/@writer"} {
		require.NotContains(t, checkoutReturnURL(host, returnParam), "checkout=complete", "return: %q", returnParam)
	}
}
