package middleware

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ulims/opengo"
)

// CORSConfig configures CORS.
type CORSConfig struct {
	// AllowOrigins lists exact origins, "*" (any; incompatible with
	// credentials, so the request origin is echoed instead), or subdomain
	// wildcards such as "https://*.example.com".
	AllowOrigins     []string
	AllowMethods     []string // default GET, POST, PUT, PATCH, DELETE, OPTIONS
	AllowHeaders     []string // default: echo Access-Control-Request-Headers
	ExposeHeaders    []string // default: identity + rate-limit headers
	AllowCredentials bool
	MaxAge           int // seconds, default 600
}

// CORS handles preflight requests (204) and decorates actual responses.
// Disallowed origins get no CORS headers (the browser blocks them).
func CORS(cfg CORSConfig) opengo.Middleware {
	if len(cfg.AllowMethods) == 0 {
		cfg.AllowMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	}
	if len(cfg.ExposeHeaders) == 0 {
		cfg.ExposeHeaders = []string{HeaderRequestID, HeaderCorrelationID, HeaderTraceID,
			"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "Retry-After", "X-Response-Time"}
	}
	if cfg.MaxAge == 0 {
		cfg.MaxAge = 600
	}
	methods := strings.Join(cfg.AllowMethods, ", ")
	headers := strings.Join(cfg.AllowHeaders, ", ")
	expose := strings.Join(cfg.ExposeHeaders, ", ")
	maxAge := strconv.Itoa(cfg.MaxAge)
	anyOrigin := slices.Contains(cfg.AllowOrigins, "*")

	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			r := c.Request()
			origin := r.Header.Get("Origin")
			h := c.Response().Header()
			h.Add("Vary", "Origin")
			if origin == "" {
				return next(c)
			}
			if !anyOrigin && !originAllowed(origin, cfg.AllowOrigins) {
				if isPreflight(r) {
					return c.NoContent(http.StatusNoContent)
				}
				return next(c)
			}
			if anyOrigin && !cfg.AllowCredentials {
				h.Set("Access-Control-Allow-Origin", "*")
			} else {
				h.Set("Access-Control-Allow-Origin", origin)
			}
			if cfg.AllowCredentials {
				h.Set("Access-Control-Allow-Credentials", "true")
			}
			if isPreflight(r) {
				h.Add("Vary", "Access-Control-Request-Method")
				h.Add("Vary", "Access-Control-Request-Headers")
				h.Set("Access-Control-Allow-Methods", methods)
				if headers != "" {
					h.Set("Access-Control-Allow-Headers", headers)
				} else if req := r.Header.Get("Access-Control-Request-Headers"); req != "" {
					h.Set("Access-Control-Allow-Headers", req)
				}
				h.Set("Access-Control-Max-Age", maxAge)
				return c.NoContent(http.StatusNoContent)
			}
			if expose != "" {
				h.Set("Access-Control-Expose-Headers", expose)
			}
			return next(c)
		}
	}
}

func isPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
}

func originAllowed(origin string, allowed []string) bool {
	for _, a := range allowed {
		if strings.EqualFold(a, origin) {
			return true
		}
		// "https://*.example.com" matches "https://api.example.com" but not
		// "https://example.com" or "https://evil-example.com".
		if scheme, rest, ok := strings.Cut(a, "://*."); ok {
			prefix := scheme + "://"
			if !strings.HasPrefix(strings.ToLower(origin), strings.ToLower(prefix)) {
				continue
			}
			host := origin[len(prefix):]
			if strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(rest)) {
				return true
			}
		}
	}
	return false
}
