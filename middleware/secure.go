package middleware

import (
	"strconv"

	"github.com/ulims/opengo"
)

// SecureConfig configures the response headers set by Secure.
type SecureConfig struct {
	HSTS                  bool
	HSTSMaxAge            int // seconds, default 15552000 (180 days)
	HSTSPreload           bool
	ContentSecurityPolicy string // default "default-src 'none'; frame-ancestors 'none'" (JSON APIs)
	FrameOptions          string // default DENY
	ReferrerPolicy        string // default strict-origin-when-cross-origin
	PermissionsPolicy     string // default camera=(), microphone=(), geolocation=()
}

// Secure sets helmet-style security headers.
func Secure(cfgs ...SecureConfig) opengo.Middleware {
	var cfg SecureConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if cfg.HSTSMaxAge == 0 {
		cfg.HSTSMaxAge = 15552000
	}
	if cfg.ContentSecurityPolicy == "" {
		cfg.ContentSecurityPolicy = "default-src 'none'; frame-ancestors 'none'"
	}
	if cfg.FrameOptions == "" {
		cfg.FrameOptions = "DENY"
	}
	if cfg.ReferrerPolicy == "" {
		cfg.ReferrerPolicy = "strict-origin-when-cross-origin"
	}
	if cfg.PermissionsPolicy == "" {
		cfg.PermissionsPolicy = "camera=(), microphone=(), geolocation=()"
	}
	hsts := "max-age=" + strconv.Itoa(cfg.HSTSMaxAge) + "; includeSubDomains"
	if cfg.HSTSPreload {
		hsts += "; preload"
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			h := c.Response().Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", cfg.FrameOptions)
			h.Set("Referrer-Policy", cfg.ReferrerPolicy)
			h.Set("Permissions-Policy", cfg.PermissionsPolicy)
			h.Set("Content-Security-Policy", cfg.ContentSecurityPolicy)
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("X-XSS-Protection", "0")
			if cfg.HSTS {
				h.Set("Strict-Transport-Security", hsts)
			}
			return next(c)
		}
	}
}
