package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/ulims/opengo"
)

// Platform headers carrying the client IP on managed edges. Use one only
// when the app is reachable exclusively through that platform: anyone who
// can reach the app directly can set the header.
const (
	PlatformCloudflare      = "CF-Connecting-IP"
	PlatformGoogleAppEngine = "X-Appengine-Remote-Addr"
	PlatformFlyIO           = "Fly-Client-IP"
)

// ClientIPConfig configures ClientIPWithConfig.
type ClientIPConfig struct {
	// TrustedProxies are the CIDRs or single IPs of your proxies / load
	// balancers. Forwarding headers are believed only when the direct peer
	// is one of them.
	TrustedProxies []string
	// Headers are consulted in order (default: X-Forwarded-For). Supported:
	// "X-Forwarded-For" and "Forwarded" (RFC 7239), walked right-to-left
	// past trusted hops, and single-value headers such as "X-Real-IP".
	Headers []string
	// PlatformHeader, when set, is checked first. By default it relies on
	// platform-only ingress (see the Platform* constants).
	PlatformHeader string
	// RequireTrustedPlatformPeer accepts PlatformHeader only from a direct
	// peer in TrustedProxies or a listener allowed by TrustUnixSocket.
	RequireTrustedPlatformPeer bool
	// TrustForwardedScheme accepts the last X-Forwarded-Proto value from
	// TrustedProxies. Enable it when those proxies set or append that header.
	TrustForwardedScheme bool
	// LegacyForwardedSchemeHeaders also allows X-Forwarded-Protocol,
	// X-Forwarded-Ssl and X-Url-Scheme when TrustForwardedScheme is enabled.
	LegacyForwardedSchemeHeaders bool
	// TrustUnixSocket trusts forwarding headers on requests received over a
	// Unix listener controlled by the application.
	TrustUnixSocket bool
}

// ClientIP resolves the real client IP behind trusted proxies using
// X-Forwarded-For (see ClientIPWithConfig).
//
// When the direct peer (RemoteAddr) is inside trustedCIDRs, X-Forwarded-For
// is walked right-to-left and the first address not in trustedCIDRs is used;
// otherwise the peer address is used. Spoofed XFF from untrusted peers is
// ignored. The result is available via c.RealIP() / opengo.ClientIPFrom.
func ClientIP(trustedCIDRs ...string) opengo.Middleware {
	return ClientIPWithConfig(ClientIPConfig{TrustedProxies: trustedCIDRs})
}

// ClientIPWithConfig is ClientIP with a choice of headers and platforms.
// The first configured forwarding header present controls the result; an
// unusable header falls back to the closest verified hop or the direct peer.
func ClientIPWithConfig(cfg ClientIPConfig) opengo.Middleware {
	trusted := parseTrusted(cfg.TrustedProxies)
	headers := slices.Clone(cfg.Headers)
	if len(headers) == 0 {
		headers = []string{"X-Forwarded-For"}
	}
	isTrusted := func(a netip.Addr) bool {
		a = a.Unmap()
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			host, _, err := net.SplitHostPort(c.RemoteAddr())
			if err != nil {
				host = c.RemoteAddr()
			}
			peer, _ := netip.ParseAddr(host)
			trustedSocket := false
			if cfg.TrustUnixSocket {
				if addr, ok := c.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
					trustedSocket = strings.HasPrefix(addr.Network(), "unix")
				}
			}
			trustedPeer := trustedSocket || isTrusted(peer)
			ip := peer.Unmap()
			platformIP := false
			if cfg.PlatformHeader != "" && (trustedPeer || !cfg.RequireTrustedPlatformPeer) {
				if a := singleForwardedIP(c.Request().Header.Values(cfg.PlatformHeader)); a.IsValid() {
					ip, platformIP = a, true
				}
			}
			if trustedPeer {
				hdr := c.Request().Header
				if cfg.TrustForwardedScheme {
					c.SetScheme(forwardedScheme(hdr, cfg.LegacyForwardedSchemeHeaders))
				}
				if !platformIP {
					for _, name := range headers {
						if values := hdr.Values(name); len(values) != 0 {
							if a := clientFromHeader(values, name, isTrusted); a.IsValid() {
								ip = a
							}
							break
						}
					}
				}
			}
			if ip.IsValid() {
				c.SetClientIP(ip.String())
			}
			return next(c)
		}
	}
}

func forwardedScheme(header http.Header, legacy bool) string {
	last := func(name string) string {
		values := header.Values(name)
		if len(values) == 0 {
			return ""
		}
		v := values[len(values)-1]
		return strings.ToLower(strings.TrimSpace(v[strings.LastIndexByte(v, ',')+1:]))
	}
	if proto := last("X-Forwarded-Proto"); proto != "" || !legacy {
		return proto
	}
	if proto := last("X-Forwarded-Protocol"); proto != "" {
		return proto
	}
	if last("X-Forwarded-Ssl") == "on" {
		return "https"
	}
	return last("X-Url-Scheme")
}

func parseTrusted(cidrs []string) []netip.Prefix {
	var trusted []netip.Prefix
	for _, s := range cidrs {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			if a, err := netip.ParseAddr(s); err == nil {
				a = a.Unmap()
				trusted = append(trusted, netip.PrefixFrom(a, a.BitLen()))
				continue
			}
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			panic("opengo/middleware: invalid trusted proxy CIDR " + s)
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		trusted = append(trusted, p.Masked())
	}
	return trusted
}

// clientFromHeader extracts the client address from one forwarding header.
// List headers are walked right-to-left: the first hop that is not a trusted
// proxy is the client. A malformed hop stops the walk at the last good one.
func clientFromHeader(values []string, name string, isTrusted func(netip.Addr) bool) netip.Addr {
	var ip netip.Addr
	visit := func(hop string) bool {
		a := parseForwardedIP(hop)
		if !a.IsValid() {
			return false
		}
		ip = a
		return isTrusted(a)
	}
	switch strings.ToLower(name) {
	case "x-forwarded-for":
		for i := len(values) - 1; i >= 0; i-- {
			for v := values[i]; ; {
				comma := strings.LastIndexByte(v, ',')
				if !visit(v[comma+1:]) {
					return ip
				}
				if comma < 0 {
					break
				}
				v = v[:comma]
			}
		}
	case "forwarded":
		return forwardedClient(values, isTrusted)
	default:
		return singleForwardedIP(values)
	}
	return ip
}

func singleForwardedIP(values []string) netip.Addr {
	if len(values) != 1 {
		return netip.Addr{}
	}
	return parseForwardedIP(values[0])
}

func parseForwardedIP(value string) netip.Addr {
	a, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil || a.Zone() != "" {
		return netip.Addr{}
	}
	return a.Unmap()
}

// Scan left to right to keep quoted pairs intact without buffering a hop
// list. A malformed element clears the candidate. Each untrusted address
// replaces it, so only the last untrusted hop in the usable suffix wins.
func forwardedClient(values []string, isTrusted func(netip.Addr) bool) netip.Addr {
	var ip netip.Addr
	for _, value := range values {
		for {
			elem, rest, more, valid := cutOutsideQuotes(value, ',')
			if !valid {
				ip = netip.Addr{}
				break
			}
			hop := parseForwardedIP(forwardedElement(elem))
			if !ip.IsValid() || !hop.IsValid() || !isTrusted(hop) {
				ip = hop
			}
			if !more {
				break
			}
			value = rest
		}
	}
	return ip
}

func forwardedElement(element string) string {
	var address string
	found := false
	for {
		pair, rest, more, valid := cutOutsideQuotes(element, ';')
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !valid || !ok || k == "" || v == "" {
			return ""
		}
		if strings.EqualFold(strings.TrimSpace(k), "for") {
			if found {
				return ""
			}
			found = true
			address = strings.TrimSpace(v)
		}
		if !more {
			break
		}
		element = rest
	}
	if len(address) >= 2 && address[0] == '"' && address[len(address)-1] == '"' {
		address = address[1 : len(address)-1]
	}
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		return address[1 : len(address)-1]
	}
	return address
}

func cutOutsideQuotes(s string, sep byte) (part, rest string, more, valid bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && quoted:
			i++
		case s[i] == '"':
			quoted = !quoted
		case s[i] == sep && !quoted:
			return s[:i], s[i+1:], true, true
		}
	}
	return s, "", false, !quoted
}
