package opengo

import (
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"
)

const maxRedispatches = 8

// ErrRedispatchLoop reports that a handler exceeded the internal rewrite limit.
var ErrRedispatchLoop = NewError(http.StatusLoopDetected, "ROUTE_REDISPATCH_LOOP", "Too many internal route rewrites")

// Redispatch routes a local, absolute-path target, optionally including a
// query string, through the current app. It reuses the response writer, body,
// identity and request store and runs the destination's group and route
// middleware. App-wide middleware continues its original invocation.
// Return the result from the calling handler. The caller's route and request
// are restored when the destination returns.
func (c *Context) Redispatch(target string) error {
	if c.res.Committed() {
		return Internal("Cannot redispatch after committing the response")
	}
	if c.rewrites >= maxRedispatches {
		return ErrRedispatchLoop
	}
	u, err := url.ParseRequestURI(target)
	if err != nil || u.IsAbs() || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(target, "//") || strings.Contains(target, "#") {
		return invalidParam("path", "invalid_format", "must be a local absolute path")
	}

	c.materialize()
	prevReq, prevQuery, prevBridge := c.req, c.query, c.bridged
	prevForm := c.borrowedForm
	prevPath, prevEndpoint := c.path, c.ep
	prevKind, prevMethod := c.matchKind, c.matchMethod
	prevParams := c.params
	prevSubPath, prevRawTail, prevMounted, prevEscaped := c.subPath, c.rawTail, c.mounted, c.routeEscaped
	prevState, prevStateSet := c.state, c.stateSet
	c.rewrites++
	defer func() {
		c.rewrites--
		c.noteMultipart(c.req, c.borrowedForm)
		c.req, c.query, c.bridged = prevReq, prevQuery, prevBridge
		c.borrowedForm = prevForm
		c.path, c.ep = prevPath, prevEndpoint
		c.matchKind, c.matchMethod = prevKind, prevMethod
		c.params = prevParams
		c.subPath, c.rawTail, c.mounted, c.routeEscaped = prevSubPath, prevRawTail, prevMounted, prevEscaped
		c.state, c.stateSet, c.dirty = prevState, prevStateSet, false
	}()

	req := prevReq.Clone(prevReq.Context())
	if req.URL.RawQuery != u.RawQuery {
		req.Form = nil // Rebuild merged form values if a handler parses the new query.
	}
	req.URL.Path, req.URL.RawPath, req.URL.RawQuery, req.URL.ForceQuery = u.Path, u.RawPath, u.RawQuery, u.ForceQuery
	req.RequestURI = u.RequestURI()
	if prevBridge {
		for _, param := range prevParams {
			key := param.key
			value := ""
			if c.parent != nil {
				value = c.parent.Param(key)
			}
			req.SetPathValue(key, value)
		}
	}
	c.replaceRequest(req)
	c.query, c.bridged = nil, false
	c.path, c.matchKind = u.Path, matchNone
	c.params = nil
	c.subPath, c.rawTail, c.mounted = "", "", false
	return c.app.dispatch(c)
}

func (a *App) routeRedirect(c *Context) string {
	original := c.externalEscapedPath()
	trailing := strings.HasSuffix(original, "/")
	if c.matchKind == matchFound {
		if !a.config.RedirectTrailingSlash || c.ep.mount || trailing == strings.HasSuffix(c.RoutePattern(), "/") {
			return ""
		}
		target := original + "/"
		if trailing {
			target = strings.TrimSuffix(original, "/")
		}
		return redirectLocation(target, c.req.URL)
	}
	if !a.config.RedirectFixedPath {
		return ""
	}
	p, escaped := a.routePath(c)
	p = cleanRoutePath(path.Clean("/" + p))
	ep, parts := a.tree.fixedPath(c.req.Method, p, nil)
	if ep == nil {
		return ""
	}
	target := "/" + strings.Join(parts, "/")
	if target != "/" && (ep.mount && trailing || !ep.mount && strings.HasSuffix(ep.pattern, "/")) {
		target += "/"
	}
	if !escaped {
		target = (&url.URL{Path: target}).EscapedPath()
	}
	target = c.redirectMountBase() + target
	if target == original {
		return ""
	}
	return redirectLocation(target, c.req.URL)
}

func (c *Context) externalEscapedPath() string {
	for frame := c; frame != nil; frame = frame.parent {
		if frame.rewrites != 0 {
			return frame.redirectMountBase() + c.req.URL.EscapedPath()
		}
	}
	return c.req.URL.EscapedPath()
}

// A Location starting with // would be an authority-relative URL.
func redirectLocation(target string, original *url.URL) string {
	if target == "" || target[0] != '/' || strings.HasPrefix(target, "//") {
		return ""
	}
	decoded, err := url.PathUnescape(target)
	if err != nil {
		return ""
	}
	u := url.URL{Path: decoded, RawPath: target, RawQuery: original.RawQuery, ForceQuery: original.ForceQuery}
	location := u.RequestURI()
	if strings.HasPrefix(location, "//") {
		return ""
	}
	return location
}

// redirectMountBase recovers the matched mount path in URL-escaped form
// from the parent that stripped it before calling this router.
func (c *Context) redirectMountBase() string {
	p := c.parent
	if p == nil || !p.mounted {
		return ""
	}
	matched, escaped := p.app.routePath(p)
	tail := p.subPath
	if escaped {
		tail = p.rawTail
	}
	prefix := strings.TrimSuffix(strings.TrimSuffix(matched, tail), "/")
	if prefix == "" {
		return p.redirectMountBase()
	}
	prefix = "/" + prefix
	if !escaped {
		prefix = (&url.URL{Path: prefix}).EscapedPath()
	}
	return p.redirectMountBase() + prefix
}

// fixedPath follows the normal trie precedence on a miss, allowing
// case-insensitive literal matches and collecting their registered spelling.
func (n *node) fixedPath(method, rest string, parts []string) (*endpoint, []string) {
	if rest == "" {
		if ep := n.matchEndpoint(method, methodSlot(method)); ep != nil {
			return ep, parts
		}
	} else {
		seg, tail, _ := strings.Cut(rest, "/")
		exact := n.staticChild(seg)
		if exact != nil {
			if ep, target := exact.fixedPath(method, tail, append(parts, exact.label)); ep != nil {
				return ep, target
			}
		}
		for _, child := range n.kids {
			if child != exact && strings.EqualFold(child.label, seg) {
				if ep, target := child.fixedPath(method, tail, append(parts, child.label)); ep != nil {
					return ep, target
				}
			}
		}
		for _, child := range n.prefixed {
			value, ok := cutFoldPrefix(seg, child.prefix)
			if ok && value != "" && (child.re == nil || child.re.MatchString(value)) {
				if ep, target := child.fixedPath(method, tail, append(parts, child.prefix+value)); ep != nil {
					return ep, target
				}
			}
		}
		for _, child := range n.params {
			if child.re == nil || child.re.MatchString(seg) {
				if ep, target := child.fixedPath(method, tail, append(parts, seg)); ep != nil {
					return ep, target
				}
			}
		}
	}
	if n.wildcard != nil {
		if ep := n.wildcard.matchEndpoint(method, methodSlot(method)); ep != nil {
			if rest != "" {
				parts = append(parts, rest)
			}
			return ep, parts
		}
	}
	return nil, nil
}

func cutFoldPrefix(s, prefix string) (string, bool) {
	if value, ok := strings.CutPrefix(s, prefix); ok {
		return value, true
	}
	end := 0
	for range prefix {
		if end == len(s) {
			return "", false
		}
		_, size := utf8.DecodeRuneInString(s[end:])
		end += size
	}
	if strings.EqualFold(s[:end], prefix) {
		return s[end:], true
	}
	return "", false
}
