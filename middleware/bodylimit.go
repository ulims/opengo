package middleware

import (
	"github.com/ulims/opengo"
)

// Size units for BodyLimit.
const (
	KB int64 = 1 << 10
	MB int64 = 1 << 20
	GB int64 = 1 << 30
)

// BodyLimit caps request bodies at n bytes for the routes or group it wraps,
// overriding Config.BodyLimit (e.g. 50*middleware.MB on an upload group, a
// few KB on webhooks). A declared Content-Length over the limit is rejected
// with 413 before the body is read. Reading past the limit stops with
// http.MaxBytesError and produces 413 if the response is still uncommitted.
// The limit applies to Bind, c.Body and downstream net/http readers. n <= 0
// disables the framework default, leaving any installed reader limit in force.
func BodyLimit(n int64) opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if n > 0 && c.Request().ContentLength > n {
				return opengo.ErrPayloadTooLarge
			}
			c.SetBodyLimit(n)
			return next(c)
		}
	}
}
