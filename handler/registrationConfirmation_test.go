package handler

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegistrationConfirmationPageRequiresExplicitPost(t *testing.T) {
	var body bytes.Buffer
	require.NoError(t, registrationConfirmationPage.Execute(&body, `x"><script>alert(1)</script>`))
	html := body.String()
	require.Contains(t, html, `method="post" action="/register/complete"`)
	require.Contains(t, html, `name="password"`)
	require.Contains(t, html, `name="password2"`)
	require.Contains(t, html, `name="token"`)
	require.NotContains(t, html, "<script>")
	require.NotContains(t, html, "http://")
	require.NotContains(t, html, "https://")
}
