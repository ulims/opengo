package opengo

import (
	"fmt"
	"os"
	"strings"
)

// Mode configures development behavior per app.
type Mode string

const (
	// ReleaseMode is the default and leaves development options disabled.
	ReleaseMode Mode = "release"
	// DebugMode enables template reload and route registration diagnostics.
	DebugMode Mode = "debug"
	// TestMode labels a test app and leaves development options disabled.
	TestMode Mode = "test"
)

// ModeFromEnv reads OPENGO_MODE. An unset variable selects ReleaseMode.
// Use Config.Mode to apply the result to an app.
func ModeFromEnv() Mode {
	return resolveMode(Mode(strings.TrimSpace(os.Getenv("OPENGO_MODE"))))
}

func resolveMode(mode Mode) Mode {
	switch mode {
	case "", ReleaseMode:
		return ReleaseMode
	case DebugMode, TestMode:
		return mode
	default:
		panic(fmt.Sprintf("opengo: unknown mode %q", mode))
	}
}

// DebugRouteInfo describes a route at registration time, before fluent
// options on the returned Route have been applied.
type DebugRouteInfo struct {
	Method          string
	Pattern         string
	HandlerName     string
	MiddlewareCount int
}

// Mode reports the app's configured mode.
func (a *App) Mode() Mode { return a.config.Mode }
