// Package opengo is a standalone Go web framework built on the standard
// library. It provides modular routing, handlers that return errors, a
// configurable JSON response envelope, and request identity propagation.
//
// It is net/http-native: an *App is an http.Handler, standard
// func(http.Handler) http.Handler middleware plugs in with UseHTTP, and plain
// http.Handlers can be mounted anywhere. Routing and the native middleware
// chain allocate nothing per request.
package opengo

import (
	"context"
	"html/template"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

// Config configures an App. The zero value is usable.
type Config struct {
	// Mode defaults to ReleaseMode. DebugMode enables template reload and
	// route registration diagnostics. TestMode keeps development features off
	// unless explicitly configured.
	Mode Mode
	// DebugRoute receives new route registrations in DebugMode. By default,
	// route registrations in that mode are reported through Logger.
	DebugRoute func(DebugRouteInfo)

	// Name, Version, Environment and InstanceID are rendered into the envelope
	// (version / environment / instanceId) and used in logs and OpenAPI.
	Name        string
	Version     string
	Environment string
	InstanceID  string

	// Renderer builds response bodies. Default: EnterpriseRenderer, which is
	// encoded by a hand-written, allocation-free fast path.
	Renderer Renderer

	// JSON swaps the JSON implementation (sonic, go-json, json/v2…).
	// Default: StdJSON (encoding/json with pooled encoders).
	JSON JSONCodec

	// YAML enables c.YAML, c.BindYAML and YAML in Bind / Negotiate. There is
	// no default, to keep opengo stdlib-only (see YAMLCodec).
	YAML YAMLCodec

	// Codecs registers additional request and response formats by media type.
	// New copies the map. Codec implementations must be safe for concurrent use.
	// Built-in formats keep their existing configuration.
	Codecs map[string]MediaCodec

	// SecureJSONPrefix is prepended to arrays written by Context.SecureJSON.
	// The default is "while(1);".
	SecureJSONPrefix string

	// ReloadHTML reparses templates loaded from files, globs, or an FS on
	// each HTML response. It is intended for development.
	ReloadHTML bool

	// ErrorMapper translates application errors into *Error. Return nil to
	// fall back to the built-in rules (see AsError).
	ErrorMapper func(err error) *Error

	// ErrorHandler replaces error rendering entirely.
	ErrorHandler func(c *Context, err error)

	// IdentityFunc resolves request/correlation/trace IDs from your own
	// context keys. Default: the values set by middleware.RequestID.
	IdentityFunc func(r *http.Request) Identity

	// Validator validates bound input. Default: the built-in tag validator
	// (`validate:"required,min=1,uuid"`). Plug in go-playground/validator
	// with ValidatorFunc.
	Validator Validator

	// BodyLimit caps bodies read by Bind/Body (default 4 MiB, -1 = unlimited).
	BodyLimit int64

	// MaxMultipartMemory is the in-memory part of multipart parsing
	// (default 32 MiB; the rest spills to temp files).
	MaxMultipartMemory int64

	// AllowUnknownFields accepts JSON object fields that have no matching
	// field in the destination struct.
	AllowUnknownFields bool

	// AdvancedFormMapping enables implicit form field names, nested structs
	// and form map destinations. It also enables advanced query mapping in
	// BindQuery and in Bind for bodyless GET and HEAD requests.
	AdvancedFormMapping bool

	// JSONUseNumber decodes numbers in untyped JSON fields as json.Number.
	// A custom JSON decoder must implement UseNumber() to use this option.
	JSONUseNumber bool

	// UseRawPath routes on URL.RawPath when it is present, so %2F stays
	// inside a parameter. UseEscapedPath also covers an empty RawPath.
	UseRawPath bool

	// UseEscapedPath routes on URL.EscapedPath and takes precedence over
	// UseRawPath. Use it on both parent and mounted apps to preserve encoded
	// segment boundaries through a mount.
	UseEscapedPath bool

	// KeepEscapedPathValues keeps captured parameters encoded when routing
	// on an escaped path. The default decodes each captured value.
	KeepEscapedPathValues bool

	// CleanPath routes on path.Clean(path): "//a/./b/../c" == "/a/c".
	CleanPath bool

	// RedirectTrailingSlash redirects a matched route to its registered
	// trailing-slash spelling. By default both spellings serve the route.
	RedirectTrailingSlash bool

	// RedirectFixedPath tries a cleaned, case-insensitive path lookup after
	// a request fails normal routing. Parameter values retain their case.
	RedirectFixedPath bool

	// DisableMethodNotAllowed sends unmatched methods to NoRoute instead
	// of NoMethod. Automatic OPTIONS still runs for known paths.
	DisableMethodNotAllowed bool

	// Logger is used for 5xx and framework diagnostics. Default slog.Default().
	Logger *slog.Logger

	// Server tunes the http.Server used by Start/Serve.
	Server ServerConfig
}

// App is the root router and http.Handler.
type App struct {
	*RouterGroup

	config       Config
	renderer     Renderer
	json         JSONCodec
	stdJSON      bool
	fastEnvelope bool
	logger       *slog.Logger
	html         *template.Template
	htmlReload   func() (*template.Template, error)
	htmlLeft     string
	htmlRight    string
	funcs        template.FuncMap
	codecs       map[string]MediaCodec
	codecOffers  []string

	tree   *node
	named  map[string]*Route
	routes []*Route
	pool   sync.Pool

	middleware []Middleware
	handler    HandlerFunc
	notFound   HandlerFunc
	noMethod   HandlerFunc

	shutdownHooks    []func(context.Context) error
	shuttingDown     atomic.Bool
	activeTransports int
	drainFailed      bool
	runningHooks     bool
	mu               sync.Mutex
}

// New creates an App.
func New(cfgs ...Config) *App {
	var cfg Config
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	cfg.Mode = resolveMode(cfg.Mode)
	cfg.ReloadHTML = cfg.ReloadHTML || cfg.Mode == DebugMode
	if cfg.BodyLimit == 0 {
		cfg.BodyLimit = 4 << 20
	}
	if cfg.MaxMultipartMemory == 0 {
		cfg.MaxMultipartMemory = 32 << 20
	}
	if cfg.Validator == nil {
		cfg.Validator = DefaultValidator()
	}
	a := &App{
		config:   cfg,
		renderer: cfg.Renderer,
		json:     cfg.JSON,
		logger:   cfg.Logger,
		tree:     &node{},
		named:    map[string]*Route{},
	}
	a.configureCodecs(cfg.Codecs)
	if a.renderer == nil {
		a.renderer = EnterpriseRenderer{}
	}
	_, a.fastEnvelope = a.renderer.(EnterpriseRenderer)
	if a.json == nil {
		a.json = StdJSON{}
	}
	_, a.stdJSON = a.json.(StdJSON)
	if a.logger == nil {
		a.logger = slog.Default()
	}
	a.RouterGroup = &RouterGroup{app: a, root: true}
	a.pool.New = func() any { return newContext(a) }
	a.handler = a.dispatch
	return a
}

// Config returns the app configuration.
func (a *App) Config() Config {
	cfg := a.config
	cfg.Codecs = maps.Clone(cfg.Codecs)
	return cfg
}

// NewHandlerContext creates an unpooled context for direct handler tests.
// It resolves route metadata and parameters without invoking middleware or
// the handler. Use ServeHTTP to test the complete request pipeline.
func (a *App) NewHandlerContext(w http.ResponseWriter, r *http.Request) *Context {
	c := newContext(a)
	c.reset(w, r)
	a.match(c)
	return c
}

// Logger returns the app logger.
func (a *App) Logger() *slog.Logger { return a.logger }

// NoRoute sets the handler for unmatched paths (default: 404 envelope).
// Global middleware still runs around it.
func (a *App) NoRoute(h HandlerFunc) { a.notFound = h }

// NoMethod sets the handler for a matched path with the wrong method
// (default: 405 envelope). The Allow header is already set.
func (a *App) NoMethod(h HandlerFunc) { a.noMethod = h }

// use appends global middleware. It wraps dispatch for all requests,
// including unmatched paths and unsupported methods.
func (a *App) use(mw ...Middleware) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.middleware = append(a.middleware, mw...)
	a.handler = chain(a.dispatch, a.middleware)
}

// ServeHTTP implements http.Handler.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := a.pool.Get().(*Context)
	c.reset(w, r)
	finished := false
	defer func() {
		c.cleanupMultipart()
		if finished {
			c.release()
			a.pool.Put(c)
		}
	}()
	if nestedApps.Load() {
		a.adoptParent(c, r)
	}
	// Route first, so app-wide middleware already sees c.Route(),
	// c.RoutePattern() and path parameters, as in gin.
	a.match(c)

	var err error
	if len(a.middleware) != 0 {
		err = a.handler(c)
	} else if ep := c.ep; ep != nil && !a.config.RedirectTrailingSlash && !ep.route.custom {
		err = ep.handler(c)
	} else {
		err = a.serveMatched(c)
	}
	if err := c.bodyResult(err); err != nil {
		c.Error(err)
	}

	finished = true
}

// nestedApps is set once any *App is mounted inside another, so the common
// case skips the parent lookup entirely.
var nestedApps atomic.Bool

func (a *App) adoptParent(c *Context, r *http.Request) {
	if parent := fromContext(r.Context()); parent != nil && parent.app != a {
		// Mounted inside another opengo app: route on the remaining path.
		c.parent = parent
		c.accepted = parent.accepted
		if parent.rawBodyLimit > 0 {
			c.rawBodyLimit = parent.rawBodyLimit
			c.bodyExceeded = parent.bodyExceeded
			c.bodyReader, c.bodyReaderLimit = parent.bodyReader, parent.bodyReaderLimit
		}
		vals := c.state.values
		c.state = parent.state
		c.stateSet = true
		c.state.values = vals[:0] // the parent's values reach us through its context
		if parent.mounted {
			tail := parent.subPath
			if parent.routeEscaped && parent.app.config.KeepEscapedPathValues {
				if decoded, err := url.PathUnescape(tail); err == nil {
					tail = decoded
				}
			}
			c.path = "/" + tail
		}
	}
}

// Results of routing a request (Context.matchKind).
const (
	matchNone uint8 = iota
	matchFound
	matchNoMethod
	matchNotFound
)

// routePath applies the routing options and reports whether values are escaped.
func (a *App) routePath(c *Context) (string, bool) {
	p := c.path
	escaped := false
	switch {
	case a.config.UseEscapedPath:
		escaped = true
		switch {
		case c.parent == nil || !c.parent.mounted || c.rewrites != 0:
			p = c.req.URL.EscapedPath()
		case c.parent.routeEscaped:
			p = "/" + c.parent.rawTail
		default:
			p = (&url.URL{Path: c.path}).EscapedPath()
		}
	case a.config.UseRawPath && c.parent == nil && c.req.URL.RawPath != "":
		p = c.req.URL.RawPath
		escaped = true
	}
	if a.config.CleanPath && p != "" {
		p = path.Clean(p)
	}
	return cleanRoutePath(p), escaped
}

// match routes the request and records the outcome on c; dispatch acts on it.
func (a *App) match(c *Context) {
	var p string
	var escaped bool
	if a.config.UseEscapedPath || a.config.UseRawPath || a.config.CleanPath {
		p, escaped = a.routePath(c)
	} else {
		p = cleanRoutePath(c.path)
	}
	method := c.req.Method
	c.matchMethod = method
	c.routeEscaped = escaped

	var pathMatched bool
	ep := a.tree.match(method, methodSlot(method), p, c, &pathMatched)
	if ep == nil {
		c.ep = nil
		c.truncateParams(0)
		c.matchKind = matchNotFound
		if pathMatched && (!a.config.DisableMethodNotAllowed || method == http.MethodOptions) {
			c.matchKind = matchNoMethod
		}
		return
	}
	if escaped && ep.mount {
		c.rawTail = c.Param("*")
	}
	if escaped && !a.config.KeepEscapedPathValues {
		for i := range c.params {
			v := c.params[i].value
			if strings.IndexByte(v, '%') >= 0 {
				if u, err := url.PathUnescape(v); err == nil {
					c.params[i].value = u
				}
			}
		}
	}
	c.ep = ep
	c.matchKind = matchFound
}

// methodChanged compares the data pointer first: unless a middleware
// replaced the method, it is the very string the match was made with.
func methodChanged(now, matched string) bool {
	return unsafe.StringData(now) != unsafe.StringData(matched) && now != matched
}

func (a *App) dispatch(c *Context) error {
	if c.matchKind == matchNone || methodChanged(c.req.Method, c.matchMethod) {
		// A middleware changed the method (or ServeHTTP was bypassed).
		c.truncateParams(0)
		a.match(c)
	}
	return a.serveMatched(c)
}

func (a *App) serveMatched(c *Context) error {
	if (a.config.RedirectTrailingSlash || a.config.RedirectFixedPath) && c.req.Method != http.MethodConnect {
		if location := a.routeRedirect(c); location != "" {
			status := http.StatusTemporaryRedirect
			if c.req.Method == http.MethodGet {
				status = http.StatusMovedPermanently
			}
			c.res.Header().Set("Location", location)
			return c.NoContent(status)
		}
	}
	switch c.matchKind {
	case matchNoMethod:
		p, _ := a.routePath(c)
		c.res.Header().Set("Allow", a.tree.allowFor(p))
		if c.req.Method == http.MethodOptions {
			return c.NoContent(http.StatusNoContent)
		}
		if a.noMethod != nil {
			return a.noMethod(c)
		}
		return ErrMethodNotAllowed
	case matchNotFound:
		if a.notFound != nil {
			return a.notFound(c)
		}
		return ErrRouteNotFound
	}
	ep := c.ep
	if rt := ep.route; rt != nil && rt.custom {
		return rt.serve(c, ep.handler)
	}
	return ep.handler(c)
}

// handleError renders err unless the response is already committed.
func (a *App) handleError(c *Context, err error) {
	if a.config.ErrorHandler != nil {
		a.config.ErrorHandler(c, err)
		return
	}
	e := a.toError(err)
	if e.Status >= 500 && e.Status != StatusClientClosedRequest {
		a.logger.ErrorContext(c.Context(), "request failed",
			slog.String("method", c.req.Method),
			slog.String("path", c.req.URL.Path),
			slog.String("route", c.RoutePattern()),
			slog.Int("status", e.Status),
			slog.String("code", e.Code),
			slog.String("request_id", c.RequestID()),
			slog.Any("error", err),
		)
	}
	if c.res.Committed() {
		return
	}
	if e.Status == StatusClientClosedRequest {
		// Nobody is listening; record the status for loggers without writing.
		c.res.status = StatusClientClosedRequest
		return
	}
	var werr error
	if a.fastEnvelope {
		werr = c.writeEnterprise(e.Status, false, e.Message, nil, nil, e)
	} else {
		werr = c.JSON(e.Status, a.renderer.RenderError(c, e))
	}
	if werr != nil {
		a.logger.ErrorContext(c.Context(), "failed to write error response", slog.Any("error", werr))
	}
}

// toError resolves err into an *Error: explicit *Error, then ErrorMapper,
// then built-in fallbacks.
func (a *App) toError(err error) *Error {
	if e, ok := err.(*Error); ok {
		return e
	}
	if a.config.ErrorMapper != nil {
		if e := a.config.ErrorMapper(err); e != nil {
			return e
		}
	}
	return AsError(err)
}

// chain composes middleware so that mws[0] is the outermost.
func chain(h HandlerFunc, mws []Middleware) HandlerFunc {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// FromHTTP adapts standard net/http middleware (chi-style) to Middleware.
// Errors returned further down the chain are rendered inside the adapted
// middleware, so it observes the final status (metrics, otel, sentry).
func FromHTTP(mw func(http.Handler) http.Handler) Middleware {
	return func(next HandlerFunc) HandlerFunc {
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := fromContext(r.Context())
			prevReq, prevRes, prevForm := c.req, c.res, c.borrowedForm
			if r != prevReq {
				c.observeMultipartRequest(r, r.MultipartForm)
			}
			c.replaceRequest(r)
			if rw, ok := w.(*ResponseWriter); ok {
				c.res = rw
			} else {
				c.res = newResponseWriter(w)
			}
			if err := c.bodyResult(next(c)); err != nil {
				c.Error(err)
			}
			c.noteMultipart(c.req, c.borrowedForm)
			c.req, c.res, c.borrowedForm = prevReq, prevRes, prevForm
		})
		h := mw(inner)
		return func(c *Context) error {
			r := c.bridgeRequest()
			defer c.noteMultipart(r, r.MultipartForm)
			h.ServeHTTP(c.res, r)
			return nil
		}
	}
}

// WrapHandler adapts an http.Handler to HandlerFunc.
func WrapHandler(h http.Handler) HandlerFunc {
	if _, ok := h.(*App); ok {
		nestedApps.Store(true)
	}
	return func(c *Context) error {
		r := c.bridgeRequest()
		defer c.noteMultipart(r, r.MultipartForm)
		h.ServeHTTP(c.res, r)
		return nil
	}
}

// WrapFunc adapts an http.HandlerFunc to HandlerFunc.
func WrapFunc(h http.HandlerFunc) HandlerFunc { return WrapHandler(h) }

// RouteInfo describes a registered route.
type RouteInfo struct {
	Method  string
	Pattern string
	Name    string
}

// Routes lists every registered route, sorted by pattern then method.
func (a *App) Routes() []RouteInfo {
	out := make([]RouteInfo, 0, len(a.routes))
	for _, r := range a.routes {
		out = append(out, RouteInfo{Method: r.Method, Pattern: r.Pattern, Name: r.name})
	}
	sortRoutes(out)
	return out
}

func joinPath(prefix, p string) string {
	if prefix == "" {
		if p == "" {
			return "/"
		}
		return p
	}
	if p == "" || p == "/" {
		return prefix
	}
	return strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(p, "/")
}
