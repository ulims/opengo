package middleware

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/ulims/opengo"
)

// CodeCSRFInvalid is the error code for a missing or wrong CSRF token.
const CodeCSRFInvalid = "CSRF_TOKEN_INVALID"

// ErrCSRFInvalid is returned for unsafe requests without a valid token.
var ErrCSRFInvalid = opengo.NewError(http.StatusForbidden, CodeCSRFInvalid, "Missing or invalid CSRF token")

const csrfContextKey = "opengo.csrf"

// CSRFConfig configures CSRF.
type CSRFConfig struct {
	CookieName string // default "_csrf"
	HeaderName string // default "X-CSRF-Token"
	FormField  string // default "_csrf" (urlencoded and multipart forms)
	CookiePath string // default "/"
	Domain     string
	// Secure marks the cookie Secure. Set it whenever the site is on HTTPS.
	Secure   bool
	SameSite http.SameSite // default Lax
	MaxAge   time.Duration // default 12h
	// Skip excludes requests, e.g. API routes authenticated by bearer token.
	Skip func(c *opengo.Context) bool
}

// CSRF protects cookie-authenticated forms and browser apps with the
// double-submit cookie pattern. Safe requests (GET, HEAD, OPTIONS, TRACE)
// get a random token in a cookie, available to handlers and templates via
// CSRFToken(c). Unsafe requests must echo it in the header (HeaderName) or
// a form field (FormField); otherwise they fail with 403 CSRF_TOKEN_INVALID.
// Tokens are compared in constant time.
//
// The cookie is readable by JavaScript on purpose (SPAs copy it into the
// header). For token-free protection of modern browsers, see CrossOrigin.
func CSRF(cfgs ...CSRFConfig) opengo.Middleware {
	var cfg CSRFConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "_csrf"
	}
	if cfg.HeaderName == "" {
		cfg.HeaderName = "X-CSRF-Token"
	}
	if cfg.FormField == "" {
		cfg.FormField = "_csrf"
	}
	if cfg.CookiePath == "" {
		cfg.CookiePath = "/"
	}
	if cfg.SameSite == 0 {
		cfg.SameSite = http.SameSiteLaxMode
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = 12 * time.Hour
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if cfg.Skip != nil && cfg.Skip(c) {
				return next(c)
			}
			cookie, _ := c.Cookie(cfg.CookieName)
			switch c.Method() {
			case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
				token := cookie
				if len(token) < 32 {
					token = newCSRFToken()
					c.SetCookie(&http.Cookie{
						Name:     cfg.CookieName,
						Value:    token,
						Path:     cfg.CookiePath,
						Domain:   cfg.Domain,
						MaxAge:   int(cfg.MaxAge / time.Second),
						Secure:   cfg.Secure,
						HttpOnly: false, // the client must be able to echo it
						SameSite: cfg.SameSite,
					})
				}
				c.Set(csrfContextKey, token)
				c.Response().Header().Add("Vary", "Cookie")
				return next(c)
			}
			sent := c.Header(cfg.HeaderName)
			if sent == "" {
				sent = c.FormValue(cfg.FormField)
			}
			if cookie == "" || sent == "" || subtle.ConstantTimeCompare([]byte(cookie), []byte(sent)) != 1 {
				return ErrCSRFInvalid
			}
			c.Set(csrfContextKey, cookie)
			return next(c)
		}
	}
}

// CSRFToken returns the request's CSRF token (set by CSRF), for templates
// (<input type="hidden" name="_csrf" value="{{.csrf}}">) or API responses.
func CSRFToken(c *opengo.Context) string {
	v, _ := c.Get(csrfContextKey)
	s, _ := v.(string)
	return s
}

func newCSRFToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// CrossOrigin rejects cross-origin unsafe requests from browsers using the
// standard library's http.CrossOriginProtection (Sec-Fetch-Site, then
// Origin vs Host). It needs no tokens or cookies; non-browser clients that
// send neither header are allowed. trustedOrigins (e.g.
// "https://admin.example.com") may make cross-origin requests.
func CrossOrigin(trustedOrigins ...string) opengo.Middleware {
	p := http.NewCrossOriginProtection()
	for _, o := range trustedOrigins {
		if err := p.AddTrustedOrigin(o); err != nil {
			panic("opengo/middleware: invalid trusted origin " + o + ": " + err.Error())
		}
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if err := p.Check(c.Request()); err != nil {
				return opengo.NewError(http.StatusForbidden, opengo.CodeForbidden, "Cross-origin request blocked")
			}
			return next(c)
		}
	}
}
