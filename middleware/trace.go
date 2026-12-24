package middleware

import (
	"context"
	"encoding/hex"
	"math/rand/v2"
	"net/http"
	"strings"

	"github.com/ulims/opengo"
)

// W3C Trace Context headers.
const (
	HeaderTraceparent = "Traceparent"
	HeaderTracestate  = "Tracestate"
)

// SpanContext is this request's place in a W3C trace: the trace it belongs
// to, the span the server request is, and the caller's span.
type SpanContext struct {
	TraceID [16]byte
	SpanID  [8]byte // this request's span
	Parent  [8]byte // the caller's span; zero when this request started the trace
	Flags   byte    // 0x01 = sampled
	State   string  // tracestate, passed through untouched
	Remote  bool    // continued from an incoming traceparent
}

// TraceIDString returns the trace ID as 32 lowercase hex digits.
func (s SpanContext) TraceIDString() string { return hex.EncodeToString(s.TraceID[:]) }

// SpanIDString returns the span ID as 16 lowercase hex digits.
func (s SpanContext) SpanIDString() string { return hex.EncodeToString(s.SpanID[:]) }

// Sampled reports whether the trace is being recorded.
func (s SpanContext) Sampled() bool { return s.Flags&0x01 != 0 }

// IsValid reports whether the trace and span IDs are set.
func (s SpanContext) IsValid() bool { return s.TraceID != [16]byte{} && s.SpanID != [8]byte{} }

// Traceparent renders the header that makes this span the parent of an
// outbound call.
func (s SpanContext) Traceparent() string {
	var b [55]byte
	copy(b[:], "00-")
	hex.Encode(b[3:35], s.TraceID[:])
	b[35] = '-'
	hex.Encode(b[36:52], s.SpanID[:])
	b[52] = '-'
	hex.Encode(b[53:55], []byte{s.Flags})
	return string(b[:])
}

// Tracer receives each traced request, to export spans (an OpenTelemetry
// adapter, a log line). Start runs before the handler; the function it
// returns runs once the response is final, when c.Response().Status() and
// c.RoutePattern() are known (name the span there). An adapter may install
// its own span in the request with c.SetContext.
type Tracer interface {
	Start(c *opengo.Context, sc SpanContext) (end func(c *opengo.Context, err error))
}

// TracerFunc adapts a function to Tracer.
type TracerFunc func(c *opengo.Context, sc SpanContext) func(*opengo.Context, error)

// Start implements Tracer.
func (f TracerFunc) Start(c *opengo.Context, sc SpanContext) func(*opengo.Context, error) {
	return f(c, sc)
}

// TraceConfig configures Trace.
type TraceConfig struct {
	// Tracer, if set, is told about every request.
	Tracer Tracer
	// Untrusted starts a fresh trace instead of continuing an incoming
	// traceparent, for edges that face the internet. The caller's IDs are
	// then ignored.
	Untrusted bool
	// Sample decides whether a trace this server starts is sampled (default:
	// all). Incoming traces keep the caller's decision.
	Sample func(*opengo.Context) bool
	// Skip excludes requests.
	Skip func(*opengo.Context) bool
}

type spanKey struct{}

// Trace joins each request to a W3C Trace Context trace: it continues the
// caller's traceparent (or starts a trace), gives the request its own span
// ID, and makes the trace ID the request's identity TraceID, so it appears
// in the envelope, logs and the X-Trace-Id header. Register it after
// RequestID. Use cases read the span with SpanFrom(ctx); outbound clients
// propagate it with InjectTrace.
//
// Without a traceparent, a trace ID already in the identity (X-Trace-Id, or
// a UUID request ID) is reused when it is 32 hex digits, so existing IDs
// stay linked to the trace.
func Trace(cfgs ...TraceConfig) opengo.Middleware {
	var cfg TraceConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if cfg.Skip != nil && cfg.Skip(c) {
				return next(c)
			}
			id := c.Identity()
			var sc SpanContext
			if !cfg.Untrusted {
				sc, _ = ParseTraceparent(c.Header(HeaderTraceparent))
			}
			if sc.Remote {
				if st := c.Header(HeaderTracestate); len(st) <= 512 {
					sc.State = st
				}
			} else {
				if !parseHexID(sc.TraceID[:], strings.ReplaceAll(id.TraceID, "-", "")) {
					putRandom(sc.TraceID[:])
				}
				if cfg.Sample == nil || cfg.Sample(c) {
					sc.Flags = 0x01
				}
			}
			putRandom(sc.SpanID[:])

			traceID := sc.TraceIDString()
			if id.TraceID != traceID {
				id.TraceID = traceID
				c.SetIdentity(id)
				if h := c.Response().Header(); h.Get(HeaderTraceID) != "" {
					h.Set(HeaderTraceID, traceID)
				}
			}
			c.SetContextValue(spanKey{}, sc) // reaches c.Context() lazily, no request copy

			if cfg.Tracer == nil {
				return next(c)
			}
			end := cfg.Tracer.Start(c, sc)
			err := next(c)
			if err != nil {
				c.Error(err) // render now, so end sees the final status
			}
			if end != nil {
				end(c, err)
			}
			return nil
		}
	}
}

// SpanFrom returns the request's span from a context derived from it.
func SpanFrom(ctx context.Context) (SpanContext, bool) {
	sc, ok := ctx.Value(spanKey{}).(SpanContext)
	return sc, ok
}

// SpanOf returns the request's span.
func SpanOf(c *opengo.Context) (SpanContext, bool) {
	sc, ok := c.ContextValue(spanKey{}).(SpanContext)
	return sc, ok
}

// InjectTrace sets traceparent (and tracestate) on an outbound request's
// headers so the next service joins the same trace as a child of this
// request. It does nothing when ctx carries no span.
func InjectTrace(ctx context.Context, h http.Header) {
	sc, ok := SpanFrom(ctx)
	if !ok || !sc.IsValid() {
		return
	}
	h.Set(HeaderTraceparent, sc.Traceparent())
	if sc.State != "" {
		h.Set(HeaderTracestate, sc.State)
	}
}

// ParseTraceparent parses a W3C traceparent header. The returned span's
// Parent is the caller's span ID and Remote is true; SpanID is left for the
// receiver to fill.
func ParseTraceparent(v string) (SpanContext, bool) {
	var sc SpanContext
	v = strings.TrimSpace(v)
	// version "-" trace-id "-" parent-id "-" flags; later versions may append "-" fields.
	if len(v) < 55 || v[2] != '-' || v[35] != '-' || v[52] != '-' || (len(v) > 55 && v[55] != '-') {
		return sc, false
	}
	if !isLowerHex(v[:2]) || v[:2] == "ff" || (v[:2] == "00" && len(v) != 55) {
		return sc, false
	}
	var flags [1]byte
	if !parseHexID(sc.TraceID[:], v[3:35]) || !parseHexID(sc.Parent[:], v[36:52]) ||
		!isLowerHex(v[53:55]) {
		return SpanContext{}, false
	}
	_, _ = hex.Decode(flags[:], []byte(v[53:55]))
	sc.Flags = flags[0]
	sc.Remote = true
	return sc, true
}

// parseHexID decodes lowercase hex into dst, rejecting all-zero IDs.
func parseHexID(dst []byte, s string) bool {
	if len(s) != 2*len(dst) || !isLowerHex(s) {
		return false
	}
	if _, err := hex.Decode(dst, []byte(s)); err != nil {
		return false
	}
	for _, b := range dst {
		if b != 0 {
			return true
		}
	}
	return false
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// putRandom fills b with non-zero random bytes (IDs need not be secret).
func putRandom(b []byte) {
	for {
		var nonzero byte
		for i := 0; i < len(b); i += 8 {
			x := rand.Uint64()
			for j := 0; j < 8 && i+j < len(b); j++ {
				b[i+j] = byte(x >> (8 * j))
				nonzero |= b[i+j]
			}
		}
		if nonzero != 0 {
			return
		}
	}
}
