// Package opengos provides an opt-in singleton app for small programs.
package opengos

import (
	"sync"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

var sharedApp = sync.OnceValue(func() *opengo.App {
	return middleware.Default(opengo.Config{Mode: opengo.ModeFromEnv()})
})

// App returns the shared app. The first call reads OPENGO_MODE and installs
// access logging and panic recovery.
func App() *opengo.App { return sharedApp() }

// GET registers a GET route on the shared app.
func GET(path string, handler opengo.HandlerFunc, mw ...opengo.Middleware) *opengo.Route {
	return App().GET(path, handler, mw...)
}

// POST registers a POST route on the shared app.
func POST(path string, handler opengo.HandlerFunc, mw ...opengo.Middleware) *opengo.Route {
	return App().POST(path, handler, mw...)
}

// Use adds global middleware to the shared app.
func Use(mw ...opengo.Middleware) { App().Use(mw...) }

// Start serves the shared app, with graceful shutdown on process signals.
func Start(addr string) error { return App().Start(addr) }
