package opengo

import (
	"context"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

// HandlerFunc is the native handler signature: return an error and let the
// app render it with the standard envelope.
type HandlerFunc func(c *Context) error

// Middleware wraps a HandlerFunc. Standard func(http.Handler) http.Handler
// middleware is accepted through UseHTTP / FromHTTP.
type Middleware func(next HandlerFunc) HandlerFunc

type capturedParam struct {
	key, value string
}

// Context is the per-request state handed to handlers.
//
// It is pooled and reused: never keep it, or pass it to a goroutine, after
// the handler returns. For background work use c.Copy() (a detached
// snapshot) or context.WithoutCancel(c.Context()).
type Context struct {
	// Hot: touched on every request.
	app         *App
	req         *http.Request
	res         *ResponseWriter
	path        string // path used for routing (may be a sub-path under Mount)
	ep          *endpoint
	matchMethod string // method the match was made for
	params      []capturedParam
	err         error
	matchKind   uint8 // matchNone, matchFound, matchNoMethod, matchNotFound
	handled     bool
	dirty       bool // state not yet copied into req.Context()
	stateSet    bool // state holds something to clear
	bridged     bool // *Context injected into req.Context() for net/http code
	mounted     bool
	bodyRead    bool
	start       time.Time
	rw          ResponseWriter // root writer, reused across requests

	// Warm: used by some requests.
	subPath         string   // remainder handed to a mounted handler
	rawTail         string   // escaped remainder handed to a mounted handler
	parent          *Context // set when this app is mounted inside another opengo app
	routeEscaped    bool
	rewrites        uint8
	query           url.Values
	body            []byte
	bodyErr         error
	formErr         error
	borrowedForm    *multipart.Form
	ownedForms      []*multipart.Form
	formRequests    []multipartRequest
	bodyLimit       int64 // per-request override of Config.BodyLimit (0 = default, -1 = none)
	rawBodyLimit    int64 // tightest explicit limit on downstream readers
	bodyExceeded    *bool // allocated only when a body limit reader is installed
	bodyReader      io.ReadCloser
	bodyReaderLimit int64
	store           map[string]any
	keyStore        map[any]any
	accepted        []string // immutable request-local negotiation override
	recorded        []RecordedError
	state           requestState // identity / principal / client IP (see identity.go)

	// Cold: response envelopes.
	jsonBuffer *encBuf
	errorBody  []byte
	tsMilli    int64 // millisecond the cached timestamp was formatted for
	tsLen      int
	tsBuf      [40]byte // "2006-01-02T15:04:05.000Z"
}

func newContext(a *App) *Context {
	return &Context{app: a, params: make([]capturedParam, 0, 8)}
}

// reset starts a new request on a fresh or released context. match replaces
// the route metadata before any middleware or handler sees the context.
func (c *Context) reset(w http.ResponseWriter, r *http.Request) {
	c.rw.reset(w)
	c.res = &c.rw
	c.req = r
	c.borrowedForm = r.MultipartForm
	c.start = time.Now()
	c.path = r.URL.Path
	c.params = c.params[:0]
	c.subPath = ""
	c.rewrites = 0
	c.mounted = false
	c.dirty = false
	c.bridged = false
	c.bodyRead = false
	c.bodyLimit = 0
	c.rawBodyLimit = 0
	c.handled = false
	c.err = nil
	if len(c.store) > 0 {
		clear(c.store)
	}
	if len(c.keyStore) > 0 {
		clear(c.keyStore)
	}
}

func (c *Context) release() {
	c.req = nil
	c.borrowedForm = nil
	c.res = nil
	c.rw.w = nil
	c.parent = nil
	c.rawTail = ""
	c.clearState()
	c.body = nil
	c.bodyErr = nil
	c.bodyExceeded = nil
	c.bodyReader = nil
	c.formErr = nil
	c.query = nil
	c.accepted = nil
	if len(c.recorded) > 0 {
		clear(c.recorded)
		c.recorded = c.recorded[:0]
	}
}

// bridgeRequest returns the request for net/http code: state materialized
// and the *Context reachable via FromRequest / URLParam.
func (c *Context) bridgeRequest() *http.Request {
	c.materialize()
	if !c.bridged {
		c.bridged = true
		c.replaceRequest(c.req.WithContext(context.WithValue(c.req.Context(), contextKey, c)))
		// Expose path params to net/http code via r.PathValue, as ServeMux does.
		for _, p := range c.params {
			c.req.SetPathValue(p.key, p.value)
		}
	}
	return c.req
}

// FromRequest returns the opengo Context serving r, or nil. It works inside
// net/http handlers and middleware mounted on an opengo router.
func FromRequest(r *http.Request) *Context {
	if r == nil {
		return nil
	}
	return fromContext(r.Context())
}

func fromContext(ctx context.Context) *Context {
	c, _ := ctx.Value(contextKey).(*Context)
	return c
}

// URLParam is the drop-in replacement for chi.URLParam.
func URLParam(r *http.Request, name string) string {
	if c := FromRequest(r); c != nil {
		return c.Param(name)
	}
	return ""
}

// RoutePattern is the drop-in replacement for chi.RouteContext(ctx).RoutePattern().
// Use it as a low-cardinality metrics label.
func RoutePattern(r *http.Request) string {
	if c := FromRequest(r); c != nil {
		return c.RoutePattern()
	}
	return ""
}

func (c *Context) pushParam(k, v string) {
	c.params = append(c.params, capturedParam{key: k, value: v})
}

func (c *Context) truncateParams(n int) {
	c.params = c.params[:n]
}

// ---------------------------------------------------------------- request

// App returns the application serving this request.
func (c *Context) App() *App { return c.app }

// Request returns the current *http.Request, with opengo state (identity,
// principal, client IP) visible on its context.
func (c *Context) Request() *http.Request {
	c.materialize()
	return c.req
}

// SetRequest replaces the request (e.g. after attaching values to its context).
func (c *Context) SetRequest(r *http.Request) {
	c.materialize()
	c.replaceRequest(r)
}

// Context returns the request's context.Context; pass it to use cases.
func (c *Context) Context() context.Context {
	c.materialize()
	return c.req.Context()
}

// SetContext replaces the request context (deadlines, tracing spans).
func (c *Context) SetContext(ctx context.Context) {
	c.materialize()
	c.replaceRequest(c.req.WithContext(ctx))
}

// WithValue attaches key/value to the request context.
func (c *Context) WithValue(key, value any) {
	c.SetContext(context.WithValue(c.Context(), key, value))
}

// Response returns the tracking response writer.
func (c *Context) Response() *ResponseWriter { return c.res }

// Writer returns the response as a plain http.ResponseWriter.
func (c *Context) Writer() http.ResponseWriter { return c.res }

// Method returns the request method.
func (c *Context) Method() string { return c.req.Method }

// Path returns the request URL path.
func (c *Context) Path() string { return c.req.URL.Path }

type requestSchemeKey struct{}

// Scheme returns the effective HTTP scheme. A scheme set by trusted
// middleware takes precedence over the connection's TLS state.
func (c *Context) Scheme() string {
	if scheme, ok := c.ContextValue(requestSchemeKey{}).(string); ok {
		return scheme
	}
	if c.req.TLS != nil {
		return "https"
	}
	return "http"
}

// SetScheme sets the effective scheme to "http" or "https". Call it after
// checking the source of any forwarded scheme. Other values are ignored.
func (c *Context) SetScheme(scheme string) {
	if scheme == "http" || scheme == "https" {
		c.SetContextValue(requestSchemeKey{}, scheme)
	}
}

// RemoteAddr returns the raw peer address (host:port).
func (c *Context) RemoteAddr() string { return c.req.RemoteAddr }

// RoutePattern returns the matched route template, e.g. "/api/v1/orders/{id}".
func (c *Context) RoutePattern() string {
	if ep := c.ep; ep != nil {
		return ep.pattern
	}
	return ""
}

// Route returns the matched route (name, docs metadata), or nil.
func (c *Context) Route() *Route {
	if ep := c.ep; ep != nil {
		return ep.route
	}
	return nil
}

// Handler returns the registered handler for the matched route, or nil.
func (c *Context) Handler() HandlerFunc { return c.Route().Handler() }

// HandlerName returns the registered function name for the matched route.
func (c *Context) HandlerName() string { return c.Route().HandlerName() }

// StartTime returns when the framework started serving the request.
func (c *Context) StartTime() time.Time { return c.start }

// Param returns a path parameter ("" if absent). Params of a parent opengo
// app (when mounted) are visible too.
func (c *Context) Param(name string) string {
	for i := len(c.params) - 1; i >= 0; i-- {
		if p := c.params[i]; p.key == name {
			return p.value
		}
	}
	if c.parent != nil {
		return c.parent.Param(name)
	}
	return ""
}

// AddParam appends a parameter to this context. It is useful in direct
// handler tests. A later value for the same name takes precedence.
func (c *Context) AddParam(name, value string) {
	c.pushParam(name, value)
	if c.bridged {
		c.req.SetPathValue(name, value)
	}
}

// Params returns all path parameters as a map (allocates; prefer Param).
func (c *Context) Params() map[string]string {
	m := make(map[string]string, len(c.params))
	for _, p := range c.params {
		m[p.key] = p.value
	}
	return m
}

func invalidParam(name, code, msg string) *Error {
	return ValidationFields(name+" "+msg, FieldError{Field: name, Code: code, Message: name + " " + msg})
}

// ParamUUID returns a path parameter that must be a UUID (400 otherwise).
func (c *Context) ParamUUID(name string) (string, error) {
	raw := c.Param(name)
	if raw == "" {
		return "", invalidParam(name, "required", "is required")
	}
	if !IsUUID(raw) {
		return "", invalidParam(name, "uuid", "must be a valid UUID")
	}
	return strings.ToLower(raw), nil
}

// ParamInt returns a path parameter parsed as int (400 otherwise).
func (c *Context) ParamInt(name string) (int, error) {
	v, err := strconv.Atoi(c.Param(name))
	if err != nil {
		return 0, invalidParam(name, "invalid_type", "must be an integer")
	}
	return v, nil
}

// QueryValues returns the parsed query string (parsed once per request).
func (c *Context) QueryValues() url.Values {
	if c.query == nil {
		c.query = c.req.URL.Query()
	}
	return c.query
}

// Query returns the first query value for name.
func (c *Context) Query(name string) string {
	if c.req.URL.RawQuery == "" {
		return ""
	}
	return c.QueryValues().Get(name)
}

// QueryArray returns all values for name (?tag=a&tag=b).
func (c *Context) QueryArray(name string) []string {
	values, _ := c.GetQueryArray(name)
	return values
}

// GetQueryArray returns all values for name and reports whether the key exists.
func (c *Context) GetQueryArray(name string) ([]string, bool) {
	values, ok := c.QueryValues()[name]
	return values, ok
}

// GetQuery returns the first value and reports whether the query parameter
// was supplied, including an explicitly empty value.
func (c *Context) GetQuery(name string) (string, bool) {
	return firstValue(c.QueryArray(name))
}

// QueryMap returns the first value for each bracketed query key, such as
// filter[status] and filter[owner].
func (c *Context) QueryMap(name string) map[string]string {
	values, _ := c.GetQueryMap(name)
	return values
}

// GetQueryMap returns bracketed query values and reports whether any matched.
func (c *Context) GetQueryMap(name string) (map[string]string, bool) {
	values := bracketValues(c.QueryValues(), name)
	return values, len(values) > 0
}

func firstValue(values []string) (string, bool) {
	if len(values) == 0 {
		return "", false
	}
	return values[0], true
}

func bracketValues(values url.Values, name string) map[string]string {
	result := make(map[string]string)
	prefix := name + "["
	for key, entries := range values {
		subkey, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		subkey, ok = strings.CutSuffix(subkey, "]")
		if ok && subkey != "" && !strings.ContainsAny(subkey, "[]") && len(entries) > 0 {
			result[subkey] = entries[0]
		}
	}
	return result
}

// QueryDefault returns the query value or def when absent/empty.
func (c *Context) QueryDefault(name, def string) string {
	if v := c.Query(name); v != "" {
		return v
	}
	return def
}

// DefaultQuery returns def when the key is absent. It preserves empty values.
func (c *Context) DefaultQuery(name, def string) string {
	if value, ok := c.GetQuery(name); ok {
		return value
	}
	return def
}

// QueryInt parses an integer query value, returning def when absent.
func (c *Context) QueryInt(name string, def int) (int, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, invalidParam(name, "invalid_type", "must be an integer")
	}
	return v, nil
}

// QueryBool parses a boolean query value, returning def when absent.
func (c *Context) QueryBool(name string, def bool) (bool, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, invalidParam(name, "invalid_type", "must be a boolean")
	}
	return v, nil
}

// Header returns a request header value.
func (c *Context) Header(name string) string { return c.req.Header.Get(name) }

// SetHeader sets a response header.
func (c *Context) SetHeader(name, value string) { c.res.Header().Set(name, value) }

// ContentType returns the request media type without parameters.
func (c *Context) ContentType() string {
	ct := c.req.Header.Get("Content-Type")
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}

// IsWebSocket reports whether the request is a WebSocket upgrade.
func (c *Context) IsWebSocket() bool {
	return strings.EqualFold(c.req.Header.Get("Upgrade"), "websocket") &&
		strings.Contains(strings.ToLower(c.req.Header.Get("Connection")), "upgrade")
}

// RealIP returns the trusted client IP (middleware.ClientIP) or the peer host.
func (c *Context) RealIP() string {
	if c.state.clientIP != "" {
		return c.state.clientIP
	}
	if ip := ClientIPFrom(c.req.Context()); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(c.req.RemoteAddr)
	if err != nil {
		return c.req.RemoteAddr
	}
	return host
}

// Identity returns request/correlation/trace IDs.
func (c *Context) Identity() Identity {
	switch {
	case c.app.config.IdentityFunc != nil:
		return c.app.config.IdentityFunc(c.Request()).Resolve()
	case c.state.hasIdentity:
		return c.state.identity.Resolve()
	}
	if state := stateFrom(c.req.Context()); state != nil {
		return state.identity.Resolve()
	}
	return Identity{}
}

// RequestID returns the per-hop request ID.
func (c *Context) RequestID() string { return c.Identity().RequestID }

// CorrelationID returns the correlation ID.
func (c *Context) CorrelationID() string { return c.Identity().CorrelationID }

// TraceID returns the trace ID.
func (c *Context) TraceID() string { return c.Identity().TraceID }

func (c *Context) idempotencyKey() string {
	if v := c.req.Header["Idempotency-Key"]; len(v) > 0 {
		return strings.TrimSpace(v[0])
	}
	return ""
}

// Set stores a request-scoped value. Use AsContext to include it in a context.Context.
func (c *Context) Set(key string, value any) {
	if c.store == nil {
		c.store = make(map[string]any, 4)
	}
	c.store[key] = value
}

// Get returns a value stored with Set.
func (c *Context) Get(key string) (any, bool) {
	v, ok := c.store[key]
	return v, ok
}

// Delete removes a request-scoped value stored with Set.
func (c *Context) Delete(key string) { delete(c.store, key) }

// Value returns a value stored with Set as T.
//
//	tenant, ok := opengo.Value[string](c, "tenant")
func Value[T any](c *Context, key string) (T, bool) {
	v, ok := c.store[key].(T)
	return v, ok
}

// MustValue returns a value stored with Set as T. It panics when the value
// is missing or has the wrong type.
func MustValue[T any](c *Context, key string) T {
	if v, ok := Value[T](c, key); ok {
		return v
	}
	panic("opengo: missing or incorrectly typed request value " + key)
}

// Copy returns a detached snapshot safe to use from another goroutine after
// the handler returns: params, route, identity, principal and stored values
// are copied, the context is no longer cancelled with the request, and the
// response writer discards output.
func (c *Context) Copy() *Context {
	r := c.Request()
	cp := &Context{
		app:      c.app,
		req:      r.WithContext(context.WithoutCancel(r.Context())),
		start:    c.start,
		path:     c.path,
		ep:       c.ep,
		params:   append([]capturedParam(nil), c.params...),
		state:    c.state,
		accepted: c.accepted,
		recorded: append([]RecordedError(nil), c.recorded...),
		handled:  true,
	}
	cp.rw.w = discardWriter{h: http.Header{}}
	cp.res = &cp.rw
	if len(c.store) > 0 {
		cp.store = maps.Clone(c.store)
	}
	if len(c.keyStore) > 0 {
		cp.keyStore = maps.Clone(c.keyStore)
	}
	if c.parent != nil {
		cp.parent = c.parent.Copy()
	}
	return cp
}

type discardWriter struct{ h http.Header }

func (d discardWriter) Header() http.Header         { return d.h }
func (d discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (d discardWriter) WriteHeader(int)             {}

// ---------------------------------------------------------------- response

// JSON writes v as JSON with status, without the envelope.
func (c *Context) JSON(status int, v any) error {
	b := c.jsonBuffer
	c.jsonBuffer = nil // A marshaler or response hook can render again.
	if b == nil {
		b = getBuf()
	}
	defer c.keepJSONBuffer(b)
	if err := c.app.appendValue(b, v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	b.WriteByte('\n')
	return c.writeJSONBytes(status, b.Bytes())
}

func (c *Context) keepJSONBuffer(b *encBuf) {
	if c.jsonBuffer != nil || b.Cap() > maxPooledJSONBuffer {
		putBuf(b)
		return
	}
	b.Reset()
	c.jsonBuffer = b
}

// Success writes the standard success envelope.
func (c *Context) Success(status int, message string, data any) error {
	return c.SuccessMeta(status, message, data, nil)
}

// SuccessMeta writes the standard success envelope with a meta block.
func (c *Context) SuccessMeta(status int, message string, data, meta any) error {
	if message == "" {
		message = "Request Successful"
	}
	if c.app.fastEnvelope {
		return c.writeEnterprise(status, true, message, data, meta, nil)
	}
	return c.JSON(status, c.app.renderer.RenderSuccess(c, status, message, data, meta))
}

// OK writes a 200 envelope.
func (c *Context) OK(data any) error { return c.Success(http.StatusOK, "", data) }

// Created writes a 201 envelope.
func (c *Context) Created(data any) error {
	return c.Success(http.StatusCreated, "Resource created successfully", data)
}

// Accepted writes a 202 envelope (async commands, queued jobs).
func (c *Context) Accepted(data any) error {
	return c.Success(http.StatusAccepted, "Request accepted", data)
}

// Paginated writes a list envelope with pagination metadata in meta.pagination.
func (c *Context) Paginated(data any, page PageMeta) error {
	return c.SuccessMeta(http.StatusOK, "", data, paginationMeta{page.normalize()})
}

type paginationMeta struct {
	Pagination PageMeta `json:"pagination"`
}

// NoContent writes a status with no body (e.g. 204).
func (c *Context) NoContent(status int) error {
	c.res.WriteHeader(status)
	return nil
}

// Status sets the response status without a body.
func (c *Context) Status(status int) { c.res.WriteHeader(status) }

// String writes a text/plain body.
func (c *Context) String(status int, s string) error {
	c.res.Header()["Content-Type"] = hText
	c.res.WriteHeader(status)
	if c.req.Method == http.MethodHead {
		return nil
	}
	_, err := c.res.Write(unsafe.Slice(unsafe.StringData(s), len(s))) // io.Writer must not retain or modify
	return err
}

// Blob writes raw bytes with contentType.
func (c *Context) Blob(status int, contentType string, b []byte) error {
	c.res.Header().Set("Content-Type", contentType)
	c.res.WriteHeader(status)
	_, err := c.res.Write(b)
	return err
}

// Stream copies r to the response.
func (c *Context) Stream(status int, contentType string, r io.Reader) error {
	c.res.Header().Set("Content-Type", contentType)
	c.res.WriteHeader(status)
	_, err := io.Copy(c.res, r)
	return err
}

// Redirect sends a redirect (3xx).
func (c *Context) Redirect(status int, url string) error {
	if status < 300 || status > 308 {
		return Internal("invalid redirect status " + strconv.Itoa(status))
	}
	http.Redirect(c.res, c.req, url, status)
	return nil
}

// Error renders err immediately through the app's error handler. Middleware
// such as loggers call it to learn the final status; handlers normally just
// return the error instead.
func (c *Context) Error(err error) {
	if err == nil || c.handled {
		return
	}
	c.handled = true
	c.err = err
	c.app.handleError(c, err)
}

// Err returns the error rendered for this request, if any.
func (c *Context) Err() error { return c.err }

// clearState empties the request state, keeping the values buffer for reuse.
func (c *Context) clearState() {
	if !c.stateSet {
		return // nothing was set: skip rewriting the struct
	}
	c.stateSet = false
	vals := c.state.values
	clear(vals)
	c.state = requestState{values: vals[:0]}
}
