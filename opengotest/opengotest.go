// Package opengotest is a fluent, envelope-aware test client for opengo apps
// (or any http.Handler):
//
//	tc := opengotest.New(t, app)
//	tc.POST("/api/v1/orders").Bearer("vendor-token").JSON(body).
//		Expect(201).
//		ExpectMessage("Order placed").
//		Data(&order)
//	tc.GET("/api/v1/orders/x").Expect(400).ExpectErrorCode("VALIDATION_FAILED").ExpectField("id", "uuid")
package opengotest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ulims/opengo"
)

// Client sends requests straight into a handler (no network).
type Client struct {
	t       testing.TB
	h       http.Handler
	headers http.Header
}

// New returns a client for h.
func New(t testing.TB, h http.Handler) *Client {
	return &Client{t: t, h: h, headers: http.Header{}}
}

// NewContext creates an unpooled context and response recorder for a direct
// handler test. Pass nil for app to use a fresh app. Registered routes are
// matched, so the test can read their parameters without running middleware.
func NewContext(t testing.TB, app *opengo.App, r *http.Request) (*opengo.Context, *httptest.ResponseRecorder) {
	t.Helper()
	if app == nil {
		app = opengo.New()
	}
	w := httptest.NewRecorder()
	c := app.NewHandlerContext(w, r)
	t.Cleanup(func() {
		if form := c.Request().MultipartForm; form != nil {
			if err := form.RemoveAll(); err != nil {
				t.Errorf("opengotest: remove multipart files: %v", err)
			}
		}
	})
	return c, w
}

// WithHeader sets a header sent with every request from this client.
func (c *Client) WithHeader(k, v string) *Client {
	c.headers.Set(k, v)
	return c
}

func (c *Client) GET(path string) *Request    { return c.Request(http.MethodGet, path) }
func (c *Client) POST(path string) *Request   { return c.Request(http.MethodPost, path) }
func (c *Client) PUT(path string) *Request    { return c.Request(http.MethodPut, path) }
func (c *Client) PATCH(path string) *Request  { return c.Request(http.MethodPatch, path) }
func (c *Client) DELETE(path string) *Request { return c.Request(http.MethodDelete, path) }

// Request starts a request with any method.
func (c *Client) Request(method, path string) *Request {
	r := &Request{c: c, method: method, path: path, header: c.headers.Clone(), query: url.Values{}}
	return r
}

// Request is a request under construction. Expect* calls send it.
type Request struct {
	c      *Client
	method string
	path   string
	header http.Header
	query  url.Values
	body   io.Reader
	sent   *Response
}

func (r *Request) Header(k, v string) *Request { r.header.Set(k, v); return r }

// Bearer sets Authorization: Bearer <token>.
func (r *Request) Bearer(token string) *Request { return r.Header("Authorization", "Bearer "+token) }

// Query adds a query parameter.
func (r *Request) Query(k, v string) *Request { r.query.Add(k, v); return r }

// JSON sets a JSON body (strings and []byte are sent verbatim).
func (r *Request) JSON(v any) *Request {
	switch b := v.(type) {
	case string:
		r.body = strings.NewReader(b)
	case []byte:
		r.body = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			r.c.t.Fatalf("opengotest: marshal body: %v", err)
		}
		r.body = bytes.NewReader(raw)
	}
	r.header.Set("Content-Type", "application/json")
	return r
}

// Form sets an application/x-www-form-urlencoded body.
func (r *Request) Form(values url.Values) *Request {
	r.body = strings.NewReader(values.Encode())
	r.header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

// File sets a multipart body with fields and one file.
func (r *Request) File(field, filename string, content []byte, fields map[string]string) *Request {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile(field, filename)
	_, _ = fw.Write(content)
	_ = mw.Close()
	r.body = &buf
	r.header.Set("Content-Type", mw.FormDataContentType())
	return r
}

// Body sets a raw body and content type.
func (r *Request) Body(contentType string, body io.Reader) *Request {
	r.body = body
	r.header.Set("Content-Type", contentType)
	return r
}

// Do sends the request (once) and returns the response.
func (r *Request) Do() *Response {
	if r.sent != nil {
		return r.sent
	}
	target := r.path
	if len(r.query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + r.query.Encode()
	}
	req := httptest.NewRequest(r.method, target, r.body)
	for k, v := range r.header {
		req.Header[k] = v
	}
	w := httptest.NewRecorder()
	r.c.h.ServeHTTP(w, req)
	r.sent = &Response{t: r.c.t, ResponseRecorder: w, label: r.method + " " + target}
	return r.sent
}

// Expect sends the request and asserts the status.
func (r *Request) Expect(status int) *Response { return r.Do().Expect(status) }

// Response wraps the recorded response with assertions.
type Response struct {
	*httptest.ResponseRecorder
	t     testing.TB
	label string
	env   *opengo.APIResponse
}

func (r *Response) fail(format string, args ...any) {
	r.t.Helper()
	r.t.Errorf("%s: %s\nbody: %s", r.label, fmt.Sprintf(format, args...), truncate(r.Body.String(), 2000))
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// Expect asserts the status code.
func (r *Response) Expect(status int) *Response {
	r.t.Helper()
	if r.Code != status {
		r.fail("status = %d, want %d", r.Code, status)
	}
	return r
}

// ExpectHeader asserts a response header value.
func (r *Response) ExpectHeader(k, v string) *Response {
	r.t.Helper()
	if got := r.Header().Get(k); got != v {
		r.fail("header %s = %q, want %q", k, got, v)
	}
	return r
}

// ExpectBodyContains asserts the raw body contains s.
func (r *Response) ExpectBodyContains(s string) *Response {
	r.t.Helper()
	if !strings.Contains(r.Body.String(), s) {
		r.fail("body does not contain %q", s)
	}
	return r
}

// Envelope decodes the enterprise envelope.
func (r *Response) Envelope() *opengo.APIResponse {
	r.t.Helper()
	if r.env == nil {
		var env opengo.APIResponse
		if err := json.Unmarshal(r.Body.Bytes(), &env); err != nil {
			r.fail("body is not an envelope: %v", err)
		}
		r.env = &env
	}
	return r.env
}

// ExpectSuccess asserts success:true.
func (r *Response) ExpectSuccess() *Response {
	r.t.Helper()
	if !r.Envelope().Success {
		r.fail("success = false")
	}
	return r
}

// ExpectMessage asserts the envelope message.
func (r *Response) ExpectMessage(msg string) *Response {
	r.t.Helper()
	if got := r.Envelope().Message; got != msg {
		r.fail("message = %q, want %q", got, msg)
	}
	return r
}

// ExpectErrorCode asserts the envelope errorCode.
func (r *Response) ExpectErrorCode(code string) *Response {
	r.t.Helper()
	env := r.Envelope()
	if env.ErrorCode == nil || *env.ErrorCode != code {
		got := "<nil>"
		if env.ErrorCode != nil {
			got = *env.ErrorCode
		}
		r.fail("errorCode = %s, want %s", got, code)
	}
	return r
}

// ExpectField asserts errors[] contains field with code ("" = any code).
func (r *Response) ExpectField(field, code string) *Response {
	r.t.Helper()
	for _, f := range r.Envelope().Errors {
		if f.Field == field && (code == "" || f.Code == code) {
			return r
		}
	}
	r.fail("errors[] has no field %q with code %q", field, code)
	return r
}

// Data decodes envelope.data into v.
func (r *Response) Data(v any) *Response {
	r.t.Helper()
	var raw struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &raw); err != nil {
		r.fail("decode data: %v", err)
		return r
	}
	if err := json.Unmarshal(raw.Data, v); err != nil {
		r.fail("decode data into %T: %v", v, err)
	}
	return r
}

// JSON decodes the whole body into v.
func (r *Response) JSON(v any) *Response {
	r.t.Helper()
	if err := json.Unmarshal(r.Body.Bytes(), v); err != nil {
		r.fail("decode body into %T: %v", v, err)
	}
	return r
}
