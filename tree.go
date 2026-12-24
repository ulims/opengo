package opengo

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// methodAny registers a handler for every method (Any / Mount / Handle without a method).
const methodAny = "*"

// Method slots: the nine standard methods plus Any live in a fixed array so
// endpoint lookup is a switch + index, never a map lookup.
const (
	mGET = iota
	mHEAD
	mPOST
	mPUT
	mPATCH
	mDELETE
	mOPTIONS
	mCONNECT
	mTRACE
	mANY
	numMethodSlots
)

var slotNames = [numMethodSlots]string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace, methodAny,
}

func methodSlot(m string) int {
	switch m {
	case http.MethodGet:
		return mGET
	case http.MethodPost:
		return mPOST
	case http.MethodPut:
		return mPUT
	case http.MethodPatch:
		return mPATCH
	case http.MethodDelete:
		return mDELETE
	case http.MethodHead:
		return mHEAD
	case http.MethodOptions:
		return mOPTIONS
	case http.MethodConnect:
		return mCONNECT
	case http.MethodTrace:
		return mTRACE
	case methodAny:
		return mANY
	}
	return -1
}

// endpoint is a handler bound to one method on one node.
type endpoint struct {
	pattern string
	handler HandlerFunc
	route   *Route
	base    HandlerFunc  // handler before middleware (Route.Use rebuilds the chain)
	mws     []Middleware // group + route middleware, outermost first
	mount   bool
}

// maxLinearChildren is the fan-out above which static children use buckets.
const maxLinearChildren = 8

// node is one path segment in the routing trie. Lookup tries static segments,
// prefixed parameters, whole-segment parameters, and catch-alls in that order.
// Within each parameter group, longer prefixes and regex constraints go first.
// The matcher backtracks, so "GET /users/me" and "PUT /users/{id}" coexist.
type node struct {
	label string // static segment text

	// static children: first-byte index + slice for small fan-out; above
	// that, a 256-way first-byte bucket table (no hashing on the hot path).
	indices string
	kids    []*node
	buckets *[256][]*node

	params   []*node
	prefixed []*node
	wildcard *node

	name   string         // param or wildcard name
	expr   string         // raw regex constraint
	re     *regexp.Regexp // compiled, anchored constraint
	prefix string         // literal before a parameter within a segment

	slots      [numMethodSlots]*endpoint
	custom     map[string]*endpoint // non-standard methods (PROPFIND, …)
	nEndpoints int
}

func (n *node) staticChild(seg string) *node {
	if seg == "" || len(n.kids) == 0 {
		return nil
	}
	return n.staticPathChild(seg)
}

func (n *node) addStaticChild(seg string) *node {
	if child := n.staticChild(seg); child != nil {
		return child
	}
	child := &node{label: seg}
	n.indices += seg[:1]
	n.kids = append(n.kids, child)
	if n.buckets != nil {
		b := seg[0]
		n.buckets[b] = append(n.buckets[b], child)
	} else if len(n.kids) > maxLinearChildren {
		n.buckets = new([256][]*node)
		for _, k := range n.kids {
			n.buckets[k.label[0]] = append(n.buckets[k.label[0]], k)
		}
	}
	return child
}

// staticPathChild compares a literal directly with the remaining path.
// A segment boundary is required even when two labels share a prefix.
func (n *node) staticPathChild(path string) *node {
	first := path[0]
	if n.buckets != nil {
		for _, child := range n.buckets[first] {
			if hasSegmentPrefix(path, child.label) {
				return child
			}
		}
		return nil
	}
	for i := 0; i < len(n.indices); i++ {
		if n.indices[i] == first && hasSegmentPrefix(path, n.kids[i].label) {
			return n.kids[i]
		}
	}
	return nil
}

func hasSegmentPrefix(path, label string) bool {
	size := len(label)
	return len(path) >= size && (len(path) == size || path[size] == '/') && path[:size] == label
}

type segKind uint8

const (
	segStatic segKind = iota
	segParam
	segWildcard
)

type segment struct {
	kind   segKind
	value  string // literal, or param name
	expr   string // regex for params
	prefix string
}

// splitPattern turns "/users/{id:[0-9]+}/files/*" into segments. Braces may
// contain "/" inside a regex, so splitting is brace-aware.
func splitPattern(pattern string) ([]segment, error) {
	if pattern == "" || pattern[0] != '/' {
		return nil, fmt.Errorf("pattern %q must begin with '/'", pattern)
	}
	var raw []string
	depth, start := 0, 1
	for i := 1; i < len(pattern); i++ {
		switch pattern[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("pattern %q has unbalanced braces", pattern)
			}
		case '/':
			if depth == 0 {
				raw = append(raw, pattern[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("pattern %q has unbalanced braces", pattern)
	}
	raw = append(raw, pattern[start:])
	// A trailing slash is insignificant: "/users/" == "/users".
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}

	segs := make([]segment, 0, len(raw))
	for i, s := range raw {
		last := i == len(raw)-1
		switch {
		case s == "":
			return nil, fmt.Errorf("pattern %q contains an empty segment", pattern)
		case s == "*":
			if !last {
				return nil, fmt.Errorf("pattern %q: catch-all '*' must be the last segment", pattern)
			}
			segs = append(segs, segment{kind: segWildcard, value: "*"})
		case strings.Contains(s, "{") && s[len(s)-1] == '}':
			prefix, inner, _ := strings.Cut(s[:len(s)-1], "{")
			if strings.ContainsAny(prefix, "}*") {
				return nil, fmt.Errorf("pattern %q has an invalid parameter prefix", pattern)
			}
			if name, ok := strings.CutSuffix(inner, "..."); ok {
				if prefix != "" {
					return nil, fmt.Errorf("pattern %q: catch-all cannot have a segment prefix", pattern)
				}
				if !last {
					return nil, fmt.Errorf("pattern %q: catch-all {%s...} must be the last segment", pattern, name)
				}
				if name == "" {
					return nil, fmt.Errorf("pattern %q: catch-all needs a name", pattern)
				}
				segs = append(segs, segment{kind: segWildcard, value: name})
				continue
			}
			name, expr, _ := strings.Cut(inner, ":")
			if name == "" {
				return nil, fmt.Errorf("pattern %q: parameter needs a name", pattern)
			}
			if prefix != "" {
				depth := 0
				for _, r := range inner {
					switch r {
					case '{':
						depth++
					case '}':
						depth--
						if depth < 0 {
							return nil, fmt.Errorf("pattern %q requires exactly one parameter after its prefix", pattern)
						}
					}
				}
				if strings.ContainsAny(name, "{}") {
					return nil, fmt.Errorf("pattern %q has an invalid prefixed parameter name", pattern)
				}
			}
			segs = append(segs, segment{kind: segParam, value: name, expr: expr, prefix: prefix})
		case strings.ContainsAny(s, "{}*"):
			return nil, fmt.Errorf("pattern %q has an invalid parameter segment %q", pattern, s)
		default:
			segs = append(segs, segment{kind: segStatic, value: s})
		}
	}
	return segs, nil
}

// insert registers ep for method. It returns the node and whether the
// pattern is fully static. It panics on conflicts, like chi and gin, because
// route tables are built at startup.
func (n *node) insert(method string, ep *endpoint) (leaf *node, static bool) {
	segs, err := splitPattern(ep.pattern)
	if err != nil {
		panic("opengo: " + err.Error())
	}
	seen := map[string]bool{}
	static = true
	cur := n
	for _, s := range segs {
		switch s.kind {
		case segStatic:
			cur = cur.addStaticChild(s.value)
		case segParam:
			static = false
			if seen[s.value] {
				panic(fmt.Sprintf("opengo: pattern %q repeats parameter {%s}", ep.pattern, s.value))
			}
			seen[s.value] = true
			var child *node
			children := &cur.params
			if s.prefix != "" {
				children = &cur.prefixed
			}
			// Different names at the same position are allowed
			// ("/users/{id}" and "/users/{userID}/posts"); the matcher
			// backtracks across sibling params.
			for _, p := range *children {
				if p.prefix == s.prefix && p.expr == s.expr && p.name == s.value {
					child = p
					break
				}
			}
			if child == nil {
				child = &node{name: s.value, expr: s.expr, prefix: s.prefix}
				if s.expr != "" {
					re, err := regexp.Compile("^(?:" + s.expr + ")$")
					if err != nil {
						panic(fmt.Sprintf("opengo: pattern %q: invalid regex for {%s}: %v", ep.pattern, s.value, err))
					}
					child.re = re
				}
				*children = append(*children, child)
				// Prefer longer prefixes, then constrained parameters.
				slices.SortStableFunc(*children, func(a, b *node) int {
					switch {
					case len(a.prefix) != len(b.prefix):
						return len(b.prefix) - len(a.prefix)
					case a.re != nil && b.re == nil:
						return -1
					case a.re == nil && b.re != nil:
						return 1
					}
					return 0
				})
			}
			cur = child
		case segWildcard:
			static = false
			if cur.wildcard == nil {
				cur.wildcard = &node{name: s.value}
			} else if cur.wildcard.name != s.value {
				panic(fmt.Sprintf("opengo: pattern %q: catch-all %q conflicts with existing %q",
					ep.pattern, s.value, cur.wildcard.name))
			}
			cur = cur.wildcard
		}
	}
	slot := methodSlot(method)
	if cur.exactEndpoint(method, slot) != nil {
		panic(fmt.Sprintf("opengo: route %s %s is already registered", method, ep.pattern))
	}
	if slot >= 0 {
		cur.slots[slot] = ep
	} else {
		if cur.custom == nil {
			cur.custom = map[string]*endpoint{}
		}
		cur.custom[method] = ep
	}
	cur.nEndpoints++
	return cur, static
}

func (n *node) exactEndpoint(method string, slot int) *endpoint {
	if slot >= 0 {
		return n.slots[slot]
	}
	return n.custom[method]
}

func (n *node) matchEndpoint(method string, slot int) *endpoint {
	if ep := n.exactEndpoint(method, slot); ep != nil {
		return ep
	}
	if slot == mHEAD && n.slots[mGET] != nil {
		return n.slots[mGET]
	}
	return n.slots[mANY]
}

// allow returns the Allow header value for n.
func (n *node) allow() string {
	set := make(map[string]struct{}, n.nEndpoints+2)
	n.addMethods(set)
	return joinMethods(set)
}

// addMethods adds the methods n serves (plus implicit HEAD/OPTIONS) to set.
func (n *node) addMethods(set map[string]struct{}) {
	if n.slots[mANY] != nil {
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
			set[m] = struct{}{}
		}
		return
	}
	for i, ep := range n.slots {
		if ep != nil {
			set[slotNames[i]] = struct{}{}
		}
	}
	for m := range n.custom {
		set[m] = struct{}{}
	}
	if n.slots[mGET] != nil {
		set[http.MethodHead] = struct{}{}
	}
	set[http.MethodOptions] = struct{}{}
}

func joinMethods(set map[string]struct{}) string {
	methods := make([]string, 0, len(set))
	for m := range set {
		methods = append(methods, m)
	}
	slices.Sort(methods)
	return strings.Join(methods, ", ")
}

// allowFor returns the Allow header for path: the union of the methods of
// every route matching it. Sibling patterns that differ only in a parameter
// name (/store/{storeId} and /store/{id}) are separate nodes, so the first
// match alone would under-report.
func (n *node) allowFor(path string) string {
	set := map[string]struct{}{}
	n.collectMethods(path, set)
	return joinMethods(set)
}

func (n *node) collectMethods(path string, set map[string]struct{}) {
	if path == "" {
		if n.nEndpoints > 0 {
			n.addMethods(set)
		}
		if w := n.wildcard; w != nil && w.nEndpoints > 0 {
			w.addMethods(set)
		}
		return
	}
	seg, rest := path, ""
	if i := strings.IndexByte(path, '/'); i >= 0 {
		seg, rest = path[:i], path[i+1:]
	}
	if child := n.staticChild(seg); child != nil {
		child.collectMethods(rest, set)
	}
	for _, p := range n.prefixed {
		if value, ok := strings.CutPrefix(seg, p.prefix); ok && value != "" &&
			(p.re == nil || p.re.MatchString(value)) {
			p.collectMethods(rest, set)
		}
	}
	if seg != "" {
		for _, p := range n.params {
			if p.re != nil && !p.re.MatchString(seg) {
				continue
			}
			p.collectMethods(rest, set)
		}
	}
	if w := n.wildcard; w != nil && w.nEndpoints > 0 {
		w.addMethods(set)
	}
}

// endpoints iterates all endpoints on n (for Routes / OpenAPI).
func (n *node) endpoints(yield func(method string, ep *endpoint)) {
	for i, ep := range n.slots {
		if ep != nil {
			yield(slotNames[i], ep)
		}
	}
	for m, ep := range n.custom {
		yield(m, ep)
	}
}

// match walks a path prepared by cleanRoutePath and returns the endpoint serving
// method. It descends in a loop where there is no lower-priority alternative.
// On failure it restores the parameter count and records whether any route
// matched the path with a different method.
func (n *node) match(method string, slot int, path string, c *Context, pathMatched *bool) *endpoint {
	mark := len(c.params)
	for path != "" {
		var child *node
		switch len(n.kids) {
		case 0:
		case 1:
			if only := n.kids[0]; hasSegmentPrefix(path, only.label) {
				child = only
			}
		default:
			child = n.staticPathChild(path)
		}
		if child != nil {
			tail := path[len(child.label):]
			if tail == "" {
				// An exact literal endpoint wins before any parameter or
				// catch-all alternative at this level.
				if ep := child.matchEndpoint(method, slot); ep != nil {
					return ep
				}
			} else {
				tail = tail[1:]
			}
			if len(n.params) == 0 && len(n.prefixed) == 0 && n.wildcard == nil {
				n, path = child, tail
				continue
			}
			if ep := child.match(method, slot, tail, c, pathMatched); ep != nil {
				return ep
			}
		}
		if len(n.prefixed) != 0 || len(n.params) != 0 {
			seg, rest := path, ""
			if slash := strings.IndexByte(path, '/'); slash >= 0 {
				seg, rest = path[:slash], path[slash+1:]
			}
			if len(n.params) == 1 && len(n.prefixed) == 0 && n.wildcard == nil {
				p := n.params[0]
				if seg == "" || p.re != nil && !p.re.MatchString(seg) {
					break
				}
				c.pushParam(p.name, seg)
				n, path = p, rest
				continue
			}
			if ep := n.matchParams(method, slot, seg, rest, c, pathMatched); ep != nil {
				return ep
			}
		}
		break
	}
	if path == "" {
		if ep := n.matchEndpoint(method, slot); ep != nil {
			return ep
		}
		if n.nEndpoints != 0 {
			*pathMatched = true
		}
	}
	if w := n.wildcard; w != nil {
		if ep := w.matchEndpoint(method, slot); ep != nil {
			c.pushParam(w.name, path)
			return ep
		}
		if w.nEndpoints != 0 {
			*pathMatched = true
		}
	}
	c.truncateParams(mark)
	return nil
}

func (n *node) matchParams(method string, slot int, seg, rest string, c *Context, pathMatched *bool) *endpoint {
	mark := len(c.params)
	for _, p := range n.prefixed {
		value, ok := strings.CutPrefix(seg, p.prefix)
		if !ok || value == "" || p.re != nil && !p.re.MatchString(value) {
			continue
		}
		c.pushParam(p.name, value)
		if m := p.match(method, slot, rest, c, pathMatched); m != nil {
			return m
		}
		c.truncateParams(mark)
	}
	if seg != "" {
		for _, p := range n.params {
			if p.re != nil && !p.re.MatchString(seg) {
				continue
			}
			c.pushParam(p.name, seg)
			if m := p.match(method, slot, rest, c, pathMatched); m != nil {
				return m
			}
			c.truncateParams(mark)
		}
	}
	return nil
}

// cleanRoutePath strips the leading slash and any trailing slash.
func cleanRoutePath(p string) string {
	if p == "" {
		return ""
	}
	if p[0] == '/' {
		p = p[1:]
	}
	if len(p) > 0 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	return p
}
