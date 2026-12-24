package opengo

import (
	"context"
	"reflect"
	"strings"
)

type ctxKey int

const (
	contextKey ctxKey = iota // *Context, injected only when bridging to net/http handlers
	stateKey                 // *requestState
)

// Identity carries the identifiers used to track requests across services:
//
//   - RequestID is per hop (X-Request-Id).
//   - CorrelationID spans a business flow across services (X-Correlation-Id).
//   - TraceID is the tracing root (X-Trace-Id / traceparent).
type Identity struct {
	RequestID     string
	CorrelationID string
	TraceID       string
}

// Resolve fills an empty correlation ID from the trace ID, then the request
// ID if needed. It then fills empty trace and request IDs from the correlation ID.
func (id Identity) Resolve() Identity {
	id.RequestID = strings.TrimSpace(id.RequestID)
	id.CorrelationID = strings.TrimSpace(id.CorrelationID)
	id.TraceID = strings.TrimSpace(id.TraceID)
	if id.CorrelationID == "" {
		id.CorrelationID = id.TraceID
	}
	if id.CorrelationID == "" {
		id.CorrelationID = id.RequestID
	}
	if id.TraceID == "" {
		id.TraceID = id.CorrelationID
	}
	if id.RequestID == "" {
		id.RequestID = id.CorrelationID
	}
	return id
}

// requestState is everything opengo middleware attaches to a request. It
// lives on the pooled Context (zero allocations) and is copied into the
// request's context.Context only when user code asks for it (c.Context(),
// c.Request()), as one immutable value.
type requestState struct {
	identity     Identity
	hasIdentity  bool
	principal    any
	hasPrincipal bool
	clientIP     string
	values       []ctxValue // SetContextValue entries not yet in the context
}

type ctxValue struct{ key, val any }

// stateContext carries a materialized requestState and its context values
// in one allocation.
type stateContext struct {
	context.Context
	state requestState
}

func (s *stateContext) Value(key any) any {
	if key == stateKey {
		return &s.state
	}
	for i := len(s.state.values) - 1; i >= 0; i-- {
		if s.state.values[i].key == key {
			return s.state.values[i].val
		}
	}
	return s.Context.Value(key)
}

func stateFrom(ctx context.Context) *requestState {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(stateKey).(*requestState)
	return s
}

func withState(ctx context.Context, edit func(*requestState)) context.Context {
	s := new(requestState)
	if prev := stateFrom(ctx); prev != nil {
		*s = *prev
	}
	edit(s)
	return context.WithValue(ctx, stateKey, s)
}

// WithIdentity returns a child context carrying id.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return withState(ctx, func(s *requestState) { s.identity, s.hasIdentity = id, true })
}

// IdentityFrom returns the identity stored on ctx (zero value if none).
func IdentityFrom(ctx context.Context) Identity {
	if s := stateFrom(ctx); s != nil {
		return s.identity
	}
	return Identity{}
}

// RequestIDFrom returns the per-hop request ID stored on ctx.
func RequestIDFrom(ctx context.Context) string { return IdentityFrom(ctx).RequestID }

// CorrelationIDFrom returns the correlation ID stored on ctx.
func CorrelationIDFrom(ctx context.Context) string { return IdentityFrom(ctx).CorrelationID }

// TraceIDFrom returns the trace ID stored on ctx.
func TraceIDFrom(ctx context.Context) string { return IdentityFrom(ctx).TraceID }

// WithPrincipal stores the authenticated principal (any type) on ctx.
func WithPrincipal(ctx context.Context, principal any) context.Context {
	return withState(ctx, func(s *requestState) { s.principal, s.hasPrincipal = principal, true })
}

// PrincipalFrom returns the principal stored on ctx when it has type T.
// Use it in use cases; in handlers/middleware prefer the allocation-free
// opengo.Principal[T](c).
//
//	p, ok := opengo.PrincipalFrom[jwt.Principal](ctx)
func PrincipalFrom[T any](ctx context.Context) (T, bool) {
	var zero T
	s := stateFrom(ctx)
	if s == nil || !s.hasPrincipal {
		return zero, false
	}
	p, ok := s.principal.(T)
	return p, ok
}

// WithClientIP stores a trusted client IP on ctx.
func WithClientIP(ctx context.Context, ip string) context.Context {
	if ip == "" {
		return ctx
	}
	return withState(ctx, func(s *requestState) { s.clientIP = ip })
}

// ClientIPFrom returns the trusted client IP stored on ctx, if any.
func ClientIPFrom(ctx context.Context) string {
	if s := stateFrom(ctx); s != nil {
		return s.clientIP
	}
	return ""
}

// ---------------------------------------------------------------- Context side

// SetIdentity attaches request identity (no allocation until c.Context()).
func (c *Context) SetIdentity(id Identity) {
	c.state.identity, c.state.hasIdentity = id, true
	c.dirty, c.stateSet = true, true
}

// SetPrincipal attaches the authenticated principal.
func (c *Context) SetPrincipal(p any) {
	c.state.principal, c.state.hasPrincipal = p, true
	c.dirty, c.stateSet = true, true
}

// SetClientIP attaches the trusted client IP.
func (c *Context) SetClientIP(ip string) {
	c.state.clientIP = ip
	c.dirty, c.stateSet = true, true
}

// Principal returns the principal of type T without touching context.Context.
//
//	p, ok := opengo.Principal[jwt.Principal](c)
func Principal[T any](c *Context) (T, bool) {
	if c.state.hasPrincipal {
		p, ok := c.state.principal.(T)
		return p, ok
	}
	return PrincipalFrom[T](c.req.Context())
}

// materialize copies dirty state into the request context (one immutable
// value) so code holding a context.Context sees it.
func (c *Context) materialize() {
	if !c.dirty {
		return
	}
	c.dirty = false
	sc := &stateContext{Context: c.req.Context()}
	s := &sc.state
	if prev := stateFrom(c.req.Context()); prev != nil {
		*s = *prev
	}
	// Values already in the parent context stay reachable through it.
	s.values = nil
	if len(c.state.values) > 0 {
		s.values = append([]ctxValue(nil), c.state.values...)
		clear(c.state.values)
		c.state.values = c.state.values[:0]
	}
	if c.state.hasIdentity {
		s.identity, s.hasIdentity = c.state.identity, true
	}
	if c.state.hasPrincipal {
		s.principal, s.hasPrincipal = c.state.principal, true
	}
	if c.state.clientIP != "" {
		s.clientIP = c.state.clientIP
	}
	c.replaceRequest(c.req.WithContext(sc))
}

// SetContextValue is context.WithValue for the request, deferred: the value
// is recorded on the pooled Context and copied into the request's
// context.Context, together with identity and principal, only when code asks
// for it (c.Context(), c.Request(), bridging to net/http). Middleware that
// would otherwise call SetContext(context.WithValue(...)) on every request
// saves the request copy. key must be comparable, as for context.WithValue.
func (c *Context) SetContextValue(key, val any) {
	if key == nil || !reflect.TypeOf(key).Comparable() {
		panic("opengo: SetContextValue key must be non-nil and comparable")
	}
	c.state.values = append(c.state.values, ctxValue{key, val})
	c.dirty, c.stateSet = true, true
}

// ContextValue returns a value set with SetContextValue, or else from the
// request context, without copying the request.
func (c *Context) ContextValue(key any) any {
	for i := len(c.state.values) - 1; i >= 0; i-- {
		if c.state.values[i].key == key {
			return c.state.values[i].val
		}
	}
	return c.req.Context().Value(key)
}
