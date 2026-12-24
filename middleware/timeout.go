package middleware

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ulims/opengo"
)

// Timeout sets a deadline on the request context. Use cases and clients that
// honour ctx stop at the deadline and the error renders as 504
// REQUEST_TIMEOUT. WebSocket upgrades (and anything skip matches) are exempt.
func Timeout(d time.Duration, skip ...func(*http.Request) bool) opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if d <= 0 || c.IsWebSocket() {
				return next(c)
			}
			for _, s := range skip {
				if s(c.Request()) {
					return next(c)
				}
			}
			ctx, cancel := context.WithTimeout(c.Context(), d)
			defer cancel()
			c.SetContext(ctx)
			return next(c)
		}
	}
}

// OverrideTimeout replaces any inherited deadline (long-running handlers such
// as AI chat RPCs). Attach it per route.
func OverrideTimeout(d time.Duration) opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			parent := c.Context()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), d)
			defer cancel()
			// Still stop when the client disconnects.
			stop := context.AfterFunc(parent, func() {
				if parent.Err() == context.Canceled {
					cancel()
				}
			})
			defer stop()
			c.SetContext(ctx)
			return next(c)
		}
	}
}

// IsWebSocket reports whether r is a WebSocket upgrade.
func IsWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

// Timing sets X-Response-Time (milliseconds) just before the status line is
// written, so it is present on every response, errors included.
func Timing() opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			start := time.Now()
			c.Response().Before(func() {
				ms := float64(time.Since(start).Microseconds()) / 1000
				c.Response().Header().Set("X-Response-Time", strconv.FormatFloat(ms, 'f', 2, 64)+"ms")
			})
			return next(c)
		}
	}
}
