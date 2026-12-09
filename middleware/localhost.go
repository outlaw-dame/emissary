package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/labstack/echo/v4"
)

// Localhost confines the unauthenticated setup console to direct loopback
// connections with the literal localhost Host. Never use forwarded headers
// as evidence that a caller is local; the Host header is caller-controlled.
func Localhost() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			request := ctx.Request()
			hostname, _, _ := strings.Cut(request.Host, ":")
			if hostname != "localhost" {
				return ctx.NoContent(http.StatusNotFound)
			}

			host, _, err := net.SplitHostPort(request.RemoteAddr)
			if err != nil {
				return ctx.NoContent(http.StatusNotFound)
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !ip.Unmap().IsLoopback() {
				return ctx.NoContent(http.StatusNotFound)
			}
			for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-IP"} {
				if len(request.Header.Values(name)) != 0 {
					return ctx.NoContent(http.StatusNotFound)
				}
			}
			return next(ctx)
		}
	}
}
