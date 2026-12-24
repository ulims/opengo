package opengo

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// Route is a registered endpoint. Registration methods return it so docs,
// names and lifecycle metadata can be chained:
//
//	r.GET("/orders/{id}", h.get).
//		Name("orders.get").
//		Summary("Get an order").
//		Tags("orders").
//		Security("bearerAuth")
type Route struct {
	Method  string
	Pattern string

	app         *App
	name        string
	summary     string
	description string
	operationID string
	tags        []string
	security    []string
	hidden      bool
	deprecated  bool
	sunset      string
	successCode int
	responses   map[int]responseDoc
	typed       *typedInfo

	ep        *endpoint
	custom    bool          // per-route behaviour below is set (checked on dispatch)
	timeout   time.Duration // Timeout: 0 unset, -1 no deadline
	bodyLimit int64         // BodyLimit: 0 unset, -1 unlimited
	meta      map[string]any
}

type responseDoc struct {
	description string
	body        reflect.Type
}

// Handler returns the registered handler before middleware wrapping.
func (r *Route) Handler() HandlerFunc {
	if r == nil || r.ep == nil {
		return nil
	}
	return r.ep.base
}

// HandlerName returns the Go function name of the registered handler.
// Wrapped handlers are identified by their adapter function.
func (r *Route) HandlerName() string { return runtimeFuncName(r.Handler()) }

// MiddlewareNames returns the registered app, group and route middleware
// function names in execution order.
func (r *Route) MiddlewareNames() []string {
	if r == nil || r.ep == nil {
		return nil
	}
	names := make([]string, 0, len(r.app.middleware)+len(r.ep.mws))
	for _, mw := range r.app.middleware {
		names = append(names, runtimeFuncName(mw))
	}
	for _, mw := range r.ep.mws {
		names = append(names, runtimeFuncName(mw))
	}
	return names
}

func runtimeFuncName(fn any) string {
	if f := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()); f != nil {
		return f.Name()
	}
	return ""
}

// Name registers a unique route name for URL building (app.URL).
func (r *Route) Name(name string) *Route {
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	if prev, dup := r.app.named[name]; dup {
		panic(fmt.Sprintf("opengo: route name %q already used by %s %s", name, prev.Method, prev.Pattern))
	}
	r.name = name
	r.app.named[name] = r
	return r
}

// Summary sets the OpenAPI summary.
func (r *Route) Summary(s string) *Route { r.summary = s; return r }

// Describe sets the OpenAPI description (Markdown).
func (r *Route) Describe(s string) *Route { r.description = s; return r }

// OperationID overrides the generated OpenAPI operationId.
func (r *Route) OperationID(id string) *Route { r.operationID = id; return r }

// Tags groups the route in OpenAPI.
func (r *Route) Tags(tags ...string) *Route { r.tags = append(r.tags, tags...); return r }

// Security lists OpenAPI security schemes required by the route.
func (r *Route) Security(schemes ...string) *Route {
	r.security = append(r.security, schemes...)
	return r
}

// Hide excludes the route from OpenAPI output.
func (r *Route) Hide() *Route { r.hidden = true; return r }

// Response documents an extra response (e.g. 409 conflicts) for OpenAPI.
// body may be nil.
func (r *Route) Response(status int, description string, body any) *Route {
	if r.responses == nil {
		r.responses = map[int]responseDoc{}
	}
	var t reflect.Type
	if body != nil {
		t = reflect.TypeOf(body)
	}
	r.responses[status] = responseDoc{description: description, body: t}
	return r
}

// Deprecated marks the route deprecated: responses carry `Deprecation: true`
// (and `Sunset` when sunset, an HTTP-date or RFC 3339 date, is given), and
// OpenAPI flags the operation.
func (r *Route) Deprecated(sunset ...string) *Route {
	r.deprecated, r.custom = true, true
	if len(sunset) > 0 {
		r.sunset = sunset[0]
	}
	return r
}

// Timeout gives the route its own deadline, replacing any inherited one (an
// app-wide middleware.Timeout included) while still stopping when the client
// disconnects. Handlers that honour ctx then fail with 504 REQUEST_TIMEOUT.
// WebSocket upgrades are exempt. d <= 0 removes the deadline entirely.
//
//	api.POST("/ai/chat", h.chat).Timeout(2 * time.Minute)
func (r *Route) Timeout(d time.Duration) *Route {
	if d <= 0 {
		d = -1
	}
	r.timeout, r.custom = d, true
	return r
}

// BodyLimit overrides Config.BodyLimit for this route. A positive limit also
// bounds downstream net/http readers. Declared lengths over it get 413 before
// the handler runs. n < 0 disables the framework default, leaving any limit
// already installed by outer middleware in force.
//
//	api.POST("/uploads", h.upload).BodyLimit(50 << 20)
func (r *Route) BodyLimit(n int64) *Route {
	if n < 0 {
		n = -1
	}
	r.bodyLimit = n
	r.custom = r.custom || n != 0
	return r
}

// Use appends middleware to this route only, inside the group middleware it
// was registered with. Call it during setup, before serving.
func (r *Route) Use(mw ...Middleware) *Route {
	if len(mw) == 0 || r.ep == nil {
		return r
	}
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	r.ep.mws = append(slices.Clip(r.ep.mws), mw...)
	r.ep.handler = chain(r.ep.base, r.ep.mws)
	return r
}

// Meta attaches a value for middleware to read with c.Route().Value(key):
// required scopes, an audit action name, a cache policy.
func (r *Route) Meta(key string, value any) *Route {
	if r.meta == nil {
		r.meta = map[string]any{}
	}
	r.meta[key] = value
	return r
}

// Value returns metadata set with Meta. It is nil when absent, and when r is
// nil, as c.Route() is for requests that matched no route.
func (r *Route) Value(key string) any {
	if r == nil {
		return nil
	}
	return r.meta[key]
}

// Errors documents, for OpenAPI, the error envelopes a route can return:
//
//	api.POST("/orders", h.place).Errors(ErrOutOfStock, ErrStoreClosed)
func (r *Route) Errors(errs ...*Error) *Route {
	for _, e := range errs {
		if e == nil {
			continue
		}
		desc := e.Code
		if e.Message != "" {
			desc += ": " + e.Message
		}
		if prev, ok := r.responses[e.Status]; ok && prev.body == nil {
			desc = prev.description + "; " + desc
		}
		r.Response(e.Status, desc, nil)
	}
	return r
}

// serve applies the per-route settings, then runs the handler chain.
func (r *Route) serve(c *Context, h HandlerFunc) error {
	if r.deprecated {
		r.writeDeprecation(c)
	}
	if n := r.bodyLimit; n != 0 {
		if n > 0 && c.req.ContentLength > n {
			return ErrPayloadTooLarge
		}
		c.SetBodyLimit(n)
	}
	if r.timeout != 0 && !c.IsWebSocket() {
		parent := c.Context()
		base := context.WithoutCancel(parent)
		var ctx context.Context
		var cancel context.CancelFunc
		if r.timeout > 0 {
			ctx, cancel = context.WithTimeout(base, r.timeout)
		} else {
			ctx, cancel = context.WithCancel(base)
		}
		defer cancel()
		// Inherited deadlines are dropped, but a client disconnect still stops the work.
		stop := context.AfterFunc(parent, func() {
			if parent.Err() == context.Canceled {
				cancel()
			}
		})
		defer stop()
		c.SetContext(ctx)
	}
	return h(c)
}

func (r *Route) writeDeprecation(c *Context) {
	h := c.res.Header()
	h.Set("Deprecation", "true")
	if r.sunset != "" {
		h.Set("Sunset", r.sunset)
	}
}

// GetName returns the route name ("" if unnamed).
func (r *Route) GetName() string { return r.name }

// URL builds the path for a named route. params are key/value pairs:
//
//	app.URL("orders.get", "id", "42") // "/api/v1/orders/42"
//
// Values are path-escaped; catch-all values keep their slashes.
func (a *App) URL(name string, params ...string) (string, error) {
	a.mu.Lock()
	r, ok := a.named[name]
	a.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("opengo: no route named %q", name)
	}
	if len(params)%2 != 0 {
		return "", fmt.Errorf("opengo: URL(%q) needs key/value pairs", name)
	}
	values := make(map[string]string, len(params)/2)
	for i := 0; i < len(params); i += 2 {
		values[params[i]] = params[i+1]
	}
	segs, _ := splitPattern(r.Pattern)
	var b strings.Builder
	for _, s := range segs {
		b.WriteByte('/')
		switch s.kind {
		case segStatic:
			b.WriteString(s.value)
		case segParam:
			v, ok := values[s.value]
			if !ok {
				return "", fmt.Errorf("opengo: URL(%q) missing param %q", name, s.value)
			}
			b.WriteString(s.prefix)
			b.WriteString(url.PathEscape(v))
		case segWildcard:
			v := values[s.value]
			parts := strings.Split(strings.TrimPrefix(v, "/"), "/")
			for i, p := range parts {
				parts[i] = url.PathEscape(p)
			}
			b.WriteString(strings.Join(parts, "/"))
		}
	}
	if b.Len() == 0 {
		return "/", nil
	}
	if a.config.RedirectTrailingSlash && strings.HasSuffix(r.Pattern, "/") && !strings.HasSuffix(b.String(), "/") {
		b.WriteByte('/')
	}
	return b.String(), nil
}

// MustURL is URL that panics on error (templates, redirects).
func (a *App) MustURL(name string, params ...string) string {
	u, err := a.URL(name, params...)
	if err != nil {
		panic(err)
	}
	return u
}

// RouteByName returns a named route.
func (a *App) RouteByName(name string) (*Route, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.named[name]
	return r, ok
}

// ---------------------------------------------------------------- typed handler metadata

// typedInfo describes a handler created by Handle, for OpenAPI generation.
type typedInfo struct {
	in, out reflect.Type
	status  int
	message string
}

// typedRegistry maps a typed handler's closure to its metadata. Handle
// closures are unique heap objects, so their address identifies them.
var typedRegistry sync.Map // uintptr -> *typedInfo

func funcKey(h HandlerFunc) uintptr {
	if h == nil {
		return 0
	}
	return *(*uintptr)(unsafe.Pointer(&h))
}

func registerTyped(h HandlerFunc, info *typedInfo) HandlerFunc {
	typedRegistry.Store(funcKey(h), info)
	return h
}

func lookupTyped(h HandlerFunc) *typedInfo {
	if v, ok := typedRegistry.Load(funcKey(h)); ok {
		return v.(*typedInfo)
	}
	return nil
}
