package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"

	"github.com/ulims/opengo"
)

// BasicPrincipal is stored as the principal after BasicAuth succeeds.
type BasicPrincipal struct{ Username string }

// BasicAuth protects routes (internal dashboards, metrics) with HTTP Basic
// auth. Comparisons are constant-time over SHA-256 digests, so neither
// usernames nor password lengths leak through timing.
func BasicAuth(realm string, accounts map[string]string) opengo.Middleware {
	if realm == "" {
		realm = "Restricted"
	}
	return basicAuth(realm, accounts, false)
}

// ErrProxyAuthRequired is returned when proxy credentials are missing or invalid.
var ErrProxyAuthRequired = opengo.NewError(http.StatusProxyAuthRequired, "PROXY_AUTH_REQUIRED", "Proxy authentication required")

// BasicAuthForProxy authenticates Proxy-Authorization credentials and issues
// a Proxy-Authenticate challenge with status 407 on failure.
func BasicAuthForProxy(realm string, accounts map[string]string) opengo.Middleware {
	if realm == "" {
		realm = "Proxy Authentication Required"
	}
	return basicAuth(realm, accounts, true)
}

type proxyPrincipalKey struct{}

// ProxyPrincipal returns the authenticated proxy user. It is stored separately
// from the origin server's principal.
func ProxyPrincipal(c *opengo.Context) (BasicPrincipal, bool) {
	p, ok := c.ContextValue(proxyPrincipalKey{}).(BasicPrincipal)
	return p, ok
}

func basicAuth(realm string, accounts map[string]string, proxy bool) opengo.Middleware {
	type cred struct{ user, pass [32]byte }
	creds := make([]cred, 0, len(accounts))
	names := make([]string, 0, len(accounts))
	for u, p := range accounts {
		creds = append(creds, cred{sha256.Sum256([]byte(u)), sha256.Sum256([]byte(p))})
		names = append(names, u)
	}
	challenge := `Basic realm=` + strconv.Quote(realm) + `, charset="UTF-8"`
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			req := c.Request()
			if proxy {
				req = &http.Request{Header: http.Header{"Authorization": req.Header.Values("Proxy-Authorization")}}
			}
			user, pass, ok := req.BasicAuth()
			if ok {
				uh, ph := sha256.Sum256([]byte(user)), sha256.Sum256([]byte(pass))
				match := -1
				for i, cr := range creds { // no early exit: constant work per account
					u := subtle.ConstantTimeCompare(uh[:], cr.user[:])
					p := subtle.ConstantTimeCompare(ph[:], cr.pass[:])
					if u&p == 1 {
						match = i
					}
				}
				if match >= 0 {
					p := BasicPrincipal{Username: names[match]}
					if proxy {
						c.SetContextValue(proxyPrincipalKey{}, p)
					} else {
						c.SetPrincipal(p)
					}
					return next(c)
				}
			}
			if proxy {
				c.Response().Header().Set("Proxy-Authenticate", challenge)
				return ErrProxyAuthRequired
			}
			c.Response().Header().Set("WWW-Authenticate", challenge)
			return opengo.Unauthorized("Authentication required")
		}
	}
}
