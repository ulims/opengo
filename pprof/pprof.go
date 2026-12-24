// Package pprof mounts Go's runtime profiler (net/http/pprof) on an opengo
// router, like gin-contrib/pprof.
//
//	admin := app.Group("/internal", requireAdmin)
//	pprof.Register(admin) // /internal/debug/pprof/…
//
// Profiles expose internals (goroutine stacks, command line, heap contents)
// and CPU profiling costs real CPU: never mount them on a public route
// without authentication. Importing this package also registers the
// handlers on http.DefaultServeMux, as net/http/pprof always does.
package pprof

import (
	"net/http"
	netpprof "net/http/pprof"
	"strings"

	"github.com/ulims/opengo"
)

// DefaultPrefix is where Register mounts the profiles.
const DefaultPrefix = "/debug/pprof"

// Profiles served at {prefix}/{name}.
var named = []string{"allocs", "block", "goroutine", "heap", "mutex", "threadcreate"}

// Register mounts the pprof index and profiles under prefix (default
// DefaultPrefix) on r, with optional route middleware (e.g. auth).
func Register(r opengo.Router, prefix string, mw ...opengo.Middleware) {
	if prefix == "" {
		prefix = DefaultPrefix
	}
	prefix = "/" + strings.Trim(prefix, "/")
	g := r.Group(prefix, mw...)
	// The index links are relative, so serve it at "prefix/" only.
	g.GET("/", index)
	g.GET("/cmdline", opengo.WrapFunc(netpprof.Cmdline))
	g.GET("/profile", opengo.WrapFunc(netpprof.Profile))
	g.GET("/symbol", opengo.WrapFunc(netpprof.Symbol))
	g.POST("/symbol", opengo.WrapFunc(netpprof.Symbol))
	g.GET("/trace", opengo.WrapFunc(netpprof.Trace))
	for _, name := range named {
		g.GET("/"+name, opengo.WrapHandler(netpprof.Handler(name)))
	}
}

// index serves the profile list. A path without the trailing slash is
// redirected to it (keeping any group prefix) so relative links resolve.
func index(c *opengo.Context) error {
	if p := c.Path(); !strings.HasSuffix(p, "/") {
		return c.Redirect(http.StatusMovedPermanently, p+"/")
	}
	netpprof.Index(c.Writer(), c.Request())
	return nil
}
