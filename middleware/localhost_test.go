package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
)

func TestLocalhostSetupBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, host, remote, forwarded string
		want int
	}{
		{"direct IPv4", "localhost:8888", "127.0.0.1:54321", "", 200},
		{"direct IPv6", "localhost", "[::1]:54321", "", 200},
		{"mapped IPv4", "localhost", "[::ffff:127.0.0.1]:54321", "", 200},
		{"spoofed Host", "localhost:8888", "203.0.113.5:54321", "", 404},
		{"private peer", "localhost", "10.0.0.5:54321", "", 404},
		{"invalid peer", "localhost", "localhost:54321", "", 404},
		{"unknown peer", "localhost", "", "", 404},
		{"other Host", "example.test", "127.0.0.1:54321", "", 404},
		{"forwarded by local proxy", "localhost", "127.0.0.1:54321", "X-Forwarded-For", 404},
		{"forwarded Host", "localhost", "127.0.0.1:54321", "X-Forwarded-Host", 404},
		{"forwarded scheme", "localhost", "127.0.0.1:54321", "X-Forwarded-Proto", 404},
		{"standard forwarded", "localhost", "127.0.0.1:54321", "Forwarded", 404},
		{"real IP header", "localhost", "127.0.0.1:54321", "X-Real-IP", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "http://localhost/config", nil)
			req.Host = tc.host
			req.RemoteAddr = tc.remote
			if tc.forwarded != "" { req.Header.Set(tc.forwarded, "127.0.0.1") }
			rec := httptest.NewRecorder()
			called := false
			h := Localhost()(func(ctx echo.Context) error { called = true; return ctx.NoContent(http.StatusOK) })
			if err := h(e.NewContext(req, rec)); err != nil { t.Fatal(err) }
			if rec.Code != tc.want || called != (tc.want == 200) {
				t.Fatalf("status=%d called=%t, expected %d", rec.Code, called, tc.want)
			}
		})
	}
}
