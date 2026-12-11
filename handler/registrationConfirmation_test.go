package handler

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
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

func TestAfterRegistrationCommit(t *testing.T) {
	for _, tc := range []struct {
		name string
		next echo.HandlerFunc
		status int
		redirect string
		wantError bool
	}{
		{"committed", func(echo.Context) error { return nil }, http.StatusSeeOther, "/signin", false},
		{"rollback", func(echo.Context) error { return errors.New("transaction failed") }, http.StatusOK, "", true},
		{"registration closed", func(ctx echo.Context) error { return ctx.NoContent(http.StatusNotFound) }, http.StatusNotFound, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/register/complete", nil), recorder)
			err := AfterRegistrationCommit(tc.next)(ctx)
			if tc.wantError {
				require.Error(t, err)
				require.False(t, ctx.Response().Committed)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.status, recorder.Code)
			require.Equal(t, tc.redirect, recorder.Header().Get("Location"))
			require.Empty(t, recorder.Header().Values("Set-Cookie"))
		})
	}
}

func TestParseRegistrationConfirmationForm(t *testing.T) {
	const valid = "token=rc1.synthetic&password=one%2Btwo&password2=one%2Btwo"
	for _, tc := range []struct {
		name        string
		method      string
		query       string
		contentType string
		body        string
		chunked     bool
		valid       bool
	}{
		{"valid", http.MethodPost, "", "application/x-www-form-urlencoded", valid, false, true},
		{"valid unknown length", http.MethodPost, "", "application/x-www-form-urlencoded", valid, true, true},
		{"query credentials", http.MethodPost, "?token=rc1.synthetic", "application/x-www-form-urlencoded", "password=a&password2=a", false, false},
		{"query collision", http.MethodPost, "?password=other", "application/x-www-form-urlencoded", valid, false, false},
		{"wrong method", http.MethodGet, "", "application/x-www-form-urlencoded", valid, false, false},
		{"wrong type", http.MethodPost, "", "application/json", valid, false, false},
		{"duplicate token", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "&token=other", false, false},
		{"duplicate password", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "&password=other", false, false},
		{"malformed escape", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "%ZZ", false, false},
		{"missing password", http.MethodPost, "", "application/x-www-form-urlencoded", "token=rc1.synthetic&password2=a", false, false},
		{"empty password", http.MethodPost, "", "application/x-www-form-urlencoded", "token=rc1.synthetic&password=&password2=a", false, false},
		{"unexpected field", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "&extra=1", false, false},
		{"oversize", http.MethodPost, "", "application/x-www-form-urlencoded", valid + strings.Repeat("a", maxRegistrationConfirmationFormBytes), false, false},
		{"oversize unknown length", http.MethodPost, "", "application/x-www-form-urlencoded", valid + strings.Repeat("a", maxRegistrationConfirmationFormBytes), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/register/complete"+tc.query, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.chunked {
				req.ContentLength = -1
			}
			recorder := httptest.NewRecorder()
			token, password, confirmation, err := parseRegistrationConfirmationForm(recorder, req)
			if !tc.valid {
				require.Error(t, err)
				require.Empty(t, token)
				require.Empty(t, password)
				require.Empty(t, confirmation)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "rc1.synthetic", token)
			require.Equal(t, "one+two", password)
			require.Equal(t, password, confirmation)

			// A transaction retry must reuse the successful parse, not an exhausted body.
			againToken, againPassword, againConfirmation, err := parseRegistrationConfirmationForm(recorder, req)
			require.NoError(t, err)
			require.Equal(t, token, againToken)
			require.Equal(t, password, againPassword)
			require.Equal(t, confirmation, againConfirmation)
		})
	}
}
