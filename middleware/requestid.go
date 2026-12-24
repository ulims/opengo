// Package middleware provides opengo's built-in middleware for request
// identity, logging, recovery, authentication and other HTTP concerns.
package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/ulims/opengo"
)

// Identity headers.
const (
	HeaderRequestID     = "X-Request-Id"
	HeaderCorrelationID = "X-Correlation-Id"
	HeaderTraceID       = "X-Trace-Id"
)

// RequestIDConfig configures RequestID.
type RequestIDConfig struct {
	// Generator creates new IDs. Default: random UUIDv4.
	Generator func() string
	// OnIdentity lets a service mirror the identity onto its own context keys.
	OnIdentity func(ctx context.Context, id opengo.Identity) context.Context
}

// RequestID resolves X-Request-Id, X-Correlation-Id and X-Trace-Id using
// opengo.Identity.Resolve. It sets the response headers and makes the values
// available through opengo.IdentityFrom. Inbound values that are too long or
// contain unsafe characters are replaced.
func RequestID(cfgs ...RequestIDConfig) opengo.Middleware {
	var cfg RequestIDConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if cfg.Generator == nil {
		cfg.Generator = NewUUID
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			requestID := sanitizeID(c.Header(HeaderRequestID))
			if requestID == "" {
				requestID = cfg.Generator()
			}
			id := opengo.Identity{
				RequestID:     requestID,
				CorrelationID: sanitizeID(c.Header(HeaderCorrelationID)),
				TraceID:       sanitizeID(c.Header(HeaderTraceID)),
			}.Resolve()

			h := c.Response().Header()
			h.Set(HeaderRequestID, id.RequestID)
			h.Set(HeaderCorrelationID, id.CorrelationID)
			h.Set(HeaderTraceID, id.TraceID)

			c.SetIdentity(id) // allocation-free; copied to context.Context lazily
			if cfg.OnIdentity != nil {
				c.SetContext(cfg.OnIdentity(c.Context(), id))
			}
			return next(c)
		}
	}
}

// sanitizeID accepts 1..128 chars of [A-Za-z0-9-_.:] to keep logs and
// headers safe from injection.
func sanitizeID(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 128 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		ch := v[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			ch == '-' || ch == '_' || ch == '.' || ch == ':') {
			return ""
		}
	}
	return v
}

// NewUUID returns a random RFC 4122 version 4 UUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:], b[10:])
	return string(out[:])
}
