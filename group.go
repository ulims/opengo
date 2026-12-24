package opengo

import (
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
)

// Router is implemented by *App and *RouterGroup. Modules depend on this
// interface, never on the concrete app, so they can be mounted anywhere.
type Router interface {
	// Use adds native middleware. On the app it runs for every request
	// (including 404/405); on a group it wraps routes registered afterwards.
	Use(mw ...Middleware)
	// UseHTTP adds standard func(http.Handler) http.Handler middleware.
	UseHTTP(mw ...func(http.Handler) http.Handler)

	// Group returns a sub-router under prefix (gin/echo style).
	Group(prefix string, mw ...Middleware) Router
	// Route creates a sub-router under prefix and configures it (chi style).
	Route(prefix string, fn func(r Router)) Router
	// With returns an inline sub-router with extra middleware (chi style).
	With(mw ...Middleware) Router

	GET(path string, h HandlerFunc, mw ...Middleware) *Route
	POST(path string, h HandlerFunc, mw ...Middleware) *Route
	PUT(path string, h HandlerFunc, mw ...Middleware) *Route
	PATCH(path string, h HandlerFunc, mw ...Middleware) *Route
	DELETE(path string, h HandlerFunc, mw ...Middleware) *Route
	HEAD(path string, h HandlerFunc, mw ...Middleware) *Route
	OPTIONS(path string, h HandlerFunc, mw ...Middleware) *Route
	Any(path string, h HandlerFunc, mw ...Middleware) *Route
	Match(methods []string, path string, h HandlerFunc, mw ...Middleware) []*Route
	Add(method, path string, h HandlerFunc, mw ...Middleware) *Route

	// Handle and HandleFunc accept net/http-style patterns such as "GET /health"
	// or "/path" for any method. Their signatures match those on http.ServeMux.
	Handle(pattern string, h http.Handler)
	HandleFunc(pattern string, h http.HandlerFunc)

	// Mount attaches an http.Handler (an ogen server, a dashboard, another
	// opengo app) at prefix for every method and sub-path.
	Mount(prefix string, h http.Handler)

	// Static serves files under root at prefix (no directory listings).
	Static(prefix, root string) *Route
	// StaticFS serves an fs.FS (e.g. embed.FS) at prefix.
	StaticFS(prefix string, fsys fs.FS) *Route
	// StaticFile serves one file at path.
	StaticFile(path, file string) *Route

	// Register wires feature modules.
	Register(modules ...Module)

	// Prefix returns the router's full path prefix.
	Prefix() string
}

// Module registers a feature's routes on a Router.
type Module interface {
	Register(r Router)
}

// ModuleFunc adapts a function to Module.
type ModuleFunc func(r Router)

// Register implements Module.
func (f ModuleFunc) Register(r Router) { f(r) }

// RouterGroup is a prefix + middleware scope sharing the app's routing tree.
type RouterGroup struct {
	app    *App
	prefix string
	mws    []Middleware
	root   bool
}

var _ Router = (*RouterGroup)(nil)

func (g *RouterGroup) Prefix() string { return g.prefix }

func (g *RouterGroup) Use(mw ...Middleware) {
	if g.root {
		g.app.use(mw...)
		return
	}
	g.mws = append(g.mws, mw...)
}

func (g *RouterGroup) UseHTTP(mw ...func(http.Handler) http.Handler) {
	adapted := make([]Middleware, len(mw))
	for i, m := range mw {
		adapted[i] = FromHTTP(m)
	}
	g.Use(adapted...)
}

func (g *RouterGroup) child(prefix string, mw []Middleware) *RouterGroup {
	return &RouterGroup{
		app:    g.app,
		prefix: joinPrefix(g.prefix, prefix),
		mws:    append(slices.Clip(g.mws), mw...),
	}
}

func (g *RouterGroup) Group(prefix string, mw ...Middleware) Router {
	return g.child(prefix, mw)
}

func (g *RouterGroup) Route(prefix string, fn func(r Router)) Router {
	sub := g.child(prefix, nil)
	fn(sub)
	return sub
}

func (g *RouterGroup) With(mw ...Middleware) Router {
	return g.child("", mw)
}

func (g *RouterGroup) Add(method, path string, h HandlerFunc, mw ...Middleware) *Route {
	if h == nil {
		panic("opengo: nil handler for " + method + " " + path)
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = methodAny
	}
	pattern := joinPath(g.prefix, path)
	if g.app.config.RedirectTrailingSlash && g.prefix != "" && path == "/" {
		pattern += "/"
	}
	return g.app.addRoute(method, pattern, h, append(slices.Clip(g.mws), mw...))
}

func (a *App) addRoute(method, pattern string, h HandlerFunc, mws []Middleware) *Route {
	rt := &Route{Method: method, Pattern: pattern, app: a, typed: lookupTyped(h)}
	ep := &endpoint{pattern: pattern, handler: chain(h, mws), route: rt, base: h, mws: mws}
	rt.ep = ep

	a.registerEndpoint(ep)
	if a.config.Mode == DebugMode {
		info := DebugRouteInfo{Method: method, Pattern: pattern,
			HandlerName: rt.HandlerName(), MiddlewareCount: len(a.middleware) + len(mws)}
		if a.config.DebugRoute != nil {
			a.config.DebugRoute(info)
		} else {
			a.logger.Info("route registered", slog.String("method", method), slog.String("pattern", pattern),
				slog.String("handler", info.HandlerName), slog.Int("middleware", info.MiddlewareCount))
		}
	}
	return rt
}

func (a *App) registerEndpoint(ep *endpoint) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tree.insert(ep.route.Method, ep)
	a.routes = append(a.routes, ep.route)
}

func (g *RouterGroup) GET(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodGet, p, h, mw...)
}
func (g *RouterGroup) POST(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodPost, p, h, mw...)
}
func (g *RouterGroup) PUT(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodPut, p, h, mw...)
}
func (g *RouterGroup) PATCH(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodPatch, p, h, mw...)
}
func (g *RouterGroup) DELETE(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodDelete, p, h, mw...)
}
func (g *RouterGroup) HEAD(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodHead, p, h, mw...)
}
func (g *RouterGroup) OPTIONS(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(http.MethodOptions, p, h, mw...)
}

// MethodQuery is the HTTP QUERY method.
const MethodQuery = "QUERY"

// QUERY registers a handler for the HTTP QUERY method.
func (g *RouterGroup) QUERY(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(MethodQuery, p, h, mw...)
}
func (g *RouterGroup) Any(p string, h HandlerFunc, mw ...Middleware) *Route {
	return g.Add(methodAny, p, h, mw...)
}

func (g *RouterGroup) Match(methods []string, p string, h HandlerFunc, mw ...Middleware) []*Route {
	out := make([]*Route, len(methods))
	for i, m := range methods {
		out[i] = g.Add(m, p, h, mw...)
	}
	return out
}

func (g *RouterGroup) Handle(pattern string, h http.Handler) {
	method, path := splitMethodPattern(pattern)
	g.Add(method, path, WrapHandler(h))
}

func (g *RouterGroup) HandleFunc(pattern string, h http.HandlerFunc) {
	g.Handle(pattern, h)
}

func (g *RouterGroup) Mount(prefix string, h http.Handler) {
	wrapped := WrapHandler(h)
	mounted := func(c *Context) error {
		c.subPath = c.Param("*")
		c.mounted = true
		return wrapped(c)
	}
	base := joinPath(g.prefix, prefix)
	rt := g.app.addRoute(methodAny, strings.TrimSuffix(base, "/")+"/*", mounted, slices.Clip(g.mws)).Hide()
	rt.ep.mount = true
}

func (g *RouterGroup) Register(modules ...Module) {
	for _, m := range modules {
		m.Register(g)
	}
}

// splitMethodPattern parses "GET /path" (net/http 1.22 style) or "/path".
func splitMethodPattern(pattern string) (method, path string) {
	pattern = strings.TrimSpace(pattern)
	if i := strings.IndexByte(pattern, ' '); i > 0 && !strings.HasPrefix(pattern, "/") {
		return strings.ToUpper(pattern[:i]), strings.TrimSpace(pattern[i+1:])
	}
	return methodAny, pattern
}

func joinPrefix(prefix, p string) string {
	if p == "" || p == "/" {
		return prefix
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimSuffix(prefix, "/") + strings.TrimSuffix(p, "/")
}

func sortRoutes(rs []RouteInfo) {
	slices.SortFunc(rs, func(a, b RouteInfo) int {
		if c := strings.Compare(a.Pattern, b.Pattern); c != 0 {
			return c
		}
		return strings.Compare(a.Method, b.Method)
	})
}
