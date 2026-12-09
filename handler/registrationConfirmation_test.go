package handler

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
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
