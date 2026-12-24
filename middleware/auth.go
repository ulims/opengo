package middleware

import (
	"net/http"
	"strings"

	"github.com/ulims/opengo"
)

// PublicRoute is an endpoint that must never consume credentials: requests
// to it skip authentication entirely, so a stale Authorization header cannot
// turn a public endpoint into a 401.
type PublicRoute struct {
	Method string // "" = any method
	Path   string // exact path or route pattern, e.g. "/api/v1/stores/{id}"
}

// AuthConfig configures Auth.
type AuthConfig struct {
	// Authenticate verifies the request's credentials and returns the
	// principal stored on the context (opengo.PrincipalFrom[T]). Return an
	// *opengo.Error (usually opengo.Unauthorized) to reject.
	Authenticate func(c *opengo.Context) (principal any, err error)
	// Optional lets requests without credentials through anonymously.
	// Credentials that ARE present but invalid still fail closed (401).
	Optional bool
	// HasCredentials reports whether credentials were presented.
	// Default: non-empty Authorization header.
	HasCredentials func(r *http.Request) bool
	// PublicRoutes bypass authentication.
	PublicRoutes []PublicRoute
}

// Auth authenticates requests and stores the principal on the context.
func Auth(cfg AuthConfig) opengo.Middleware {
	if cfg.Authenticate == nil {
		panic("opengo/middleware: AuthConfig.Authenticate is required")
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if isPublic(c, cfg.PublicRoutes) {
				return next(c)
			}
			if cfg.Optional && !hasCredentials(c, cfg.HasCredentials) {
				return next(c)
			}
			p, err := cfg.Authenticate(c)
			if err != nil {
				if _, ok := err.(*opengo.Error); !ok {
					err = opengo.Unauthorized("Invalid or expired credentials").WithInternal(err)
				}
				return err
			}
			if p == nil {
				return opengo.Unauthorized("Authentication required")
			}
			c.SetPrincipal(p)
			return next(c)
		}
	}
}

func isPublic(c *opengo.Context, routes []PublicRoute) bool {
	if len(routes) == 0 {
		return false
	}
	method := c.Method()
	path := strings.TrimSuffix(c.Path(), "/")
	pattern := strings.TrimSuffix(c.RoutePattern(), "/")
	for _, rt := range routes {
		if rt.Method != "" && !strings.EqualFold(rt.Method, method) {
			continue
		}
		p := strings.TrimSuffix(rt.Path, "/")
		if p == path || (pattern != "" && p == pattern) {
			return true
		}
	}
	return false
}

// RequireAuth rejects requests without a principal of type P (401).
// Use it on groups behind an Optional Auth.
func RequireAuth[P any]() opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if _, ok := opengo.Principal[P](c); !ok {
				return opengo.Unauthorized("Authentication required")
			}
			return next(c)
		}
	}
}

// RequireRoles allows the request when the principal holds any of required
// (marketplace profile or system role — rolesOf decides). 401 without a
// principal, 403 without a matching role.
func RequireRoles[P any](rolesOf func(P) []string, required ...string) opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			p, ok := opengo.Principal[P](c)
			if !ok {
				return opengo.Unauthorized("Authentication required")
			}
			for _, have := range rolesOf(p) {
				for _, want := range required {
					if have != "" && have == want {
						return next(c)
					}
				}
			}
			return opengo.Forbidden("You do not have permission to perform this action")
		}
	}
}

func hasCredentials(c *opengo.Context, custom func(*http.Request) bool) bool {
	if custom != nil {
		return custom(c.Request())
	}
	return strings.TrimSpace(c.Header("Authorization")) != ""
}
