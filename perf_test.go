package opengo

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func marshalJSONStringForTest(s string) []byte {
	if !utf8.ValidString(s) {
		// Repair each invalid byte before marshaling. Go versions differ in
		// how they spell replacement characters introduced during marshaling.
		s = string([]rune(s))
	}
	out, _ := json.Marshal(s)
	return out
}

func TestAppendJSONStringMatchesEncodingJSON(t *testing.T) {
	cases := []string{
		"", "plain", `quote " and \ backslash`, "html <script>&</script>",
		"ctrl \x00\x01\x1f \b\f\n\r\t", "unicode é 漢字 🚀", "line\u2028sep\u2029", "bad utf8 \xff\xfe end",
	}
	for _, s := range cases {
		want := marshalJSONStringForTest(s)
		if got := appendJSONString(nil, s); string(got) != string(want) {
			t.Errorf("%q:\n got %s\nwant %s", s, got, want)
		}
	}
}

func FuzzAppendJSONString(f *testing.F) {
	f.Add("hello <world> \u2028 \xff")
	f.Fuzz(func(t *testing.T, s string) {
		want := marshalJSONStringForTest(s)
		if got := appendJSONString(nil, s); string(got) != string(want) {
			t.Fatalf("%q: got %s want %s", s, got, want)
		}
	})
}

var volatile = regexp.MustCompile(`"(timestamp|responseTime)":"[^"]*"`)

func normalize(b []byte) string { return volatile.ReplaceAllString(string(b), `"$1":"X"`) }

func TestFastEnvelopeMatchesRenderer(t *testing.T) {
	app := New(Config{Version: "2.0.0", Environment: "prod", InstanceID: "i-1"})
	type item struct {
		ID   string   `json:"id"`
		Tags []string `json:"tags"`
	}
	run := func(h HandlerFunc, render func(c *Context) any) {
		t.Helper()
		r := httptest.NewRequest("POST", "/x?a=1", nil)
		r.Header.Set("Idempotency-Key", "idem-1")
		w := httptest.NewRecorder()
		c := app.pool.Get().(*Context)
		c.reset(w, r)
		c.SetIdentity(Identity{RequestID: "req-1", CorrelationID: "corr-<1>"})
		if err := h(c); err != nil {
			c.Error(err)
		}
		want, _ := json.Marshal(render(c))
		if got, exp := normalize(w.Body.Bytes()), normalize(append(want, '\n')); got != exp {
			t.Errorf("fast envelope differs:\n got %s\nwant %s", got, exp)
		}
	}
	data := item{ID: "a&b", Tags: []string{"x"}}
	run(func(c *Context) error { return c.Created(data) }, func(c *Context) any {
		return EnterpriseRenderer{}.RenderSuccess(c, 201, "Resource created successfully", data, nil)
	})
	page := OffsetPage(2, 10, 35)
	run(func(c *Context) error { return c.Paginated([]item{data}, page) }, func(c *Context) any {
		return EnterpriseRenderer{}.RenderSuccess(c, 200, "Request Successful", []item{data}, paginationMeta{page})
	})
	e := ValidationFields("Bad <input>", FieldError{Field: "email", Code: "email", Message: "email is invalid"}).
		WithGuidance(map[string]string{"next": "/fix"})
	run(func(c *Context) error { return e }, func(c *Context) any { return EnterpriseRenderer{}.RenderError(c, e) })
	run(func(c *Context) error { return c.OK(Empty{}) }, func(c *Context) any {
		return EnterpriseRenderer{}.RenderSuccess(c, 200, "Request Successful", nil, nil)
	})
	run(func(c *Context) error {
		c.SetIdentity(Identity{RequestID: strings.Repeat("id<&>", 256)})
		return ErrRouteNotFound
	}, func(c *Context) any {
		return EnterpriseRenderer{}.RenderError(c, ErrRouteNotFound)
	})
}

type failingJSONWriter struct {
	*httptest.ResponseRecorder
}

func (w failingJSONWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestJSONEncodingAndWriteErrors(t *testing.T) {
	app := New()
	payload := struct{ Value string }{"<body>"}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	c := app.NewHandlerContext(rec, req)
	if err := c.JSON(http.StatusOK, make(chan int)); err == nil || c.Response().Committed() {
		t.Fatalf("invalid JSON committed the response or lost the error: %v", err)
	}
	c = app.NewHandlerContext(failingJSONWriter{rec}, req)
	if err := c.JSON(http.StatusOK, payload); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error = %v", err)
	}
	rec = httptest.NewRecorder()
	c.release()
	c.reset(rec, req)
	if err := c.JSON(http.StatusOK, payload); err != nil || rec.Body.String() != "{\"Value\":\"\\u003cbody\\u003e\"}\n" {
		t.Fatalf("JSON after failed write = %q, error %v", rec.Body.String(), err)
	}
}

// ---------------------------------------------------------------- allocation guarantees

type nopWriter struct{ h http.Header }

func (w *nopWriter) Header() http.Header         { return w.h }
func (w *nopWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *nopWriter) WriteHeader(int)             {}

func allocs(t *testing.T, h http.Handler, method, path string) float64 {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	w := &nopWriter{h: http.Header{}}
	return testing.AllocsPerRun(200, func() { h.ServeHTTP(w, r) })
}

func TestZeroAllocHotPaths(t *testing.T) {
	app := New()
	mw := func(next HandlerFunc) HandlerFunc { return func(c *Context) error { return next(c) } }
	app.Use(mw, mw, mw)
	app.GET("/ping", func(c *Context) error { return c.NoContent(204) })
	app.GET("/users/{id}/posts/{post:[0-9]+}", func(c *Context) error {
		_ = c.Param("post")
		return c.String(200, "ok")
	})
	app.GET("/files/*", func(c *Context) error { return nil })
	app.GET("/release/v{id:[0-9]+}", func(c *Context) error {
		_ = c.Param("id")
		return c.NoContent(204)
	})
	app.GET("/principal", func(c *Context) error {
		c.SetPrincipal("u1") // state stays on the pooled Context
		_, _ = Principal[string](c)
		_ = c.RequestID()
		return nil
	})
	for _, tc := range []struct{ method, path string }{
		{"GET", "/ping"}, {"GET", "/users/9/posts/42"}, {"GET", "/files/a/b/c"},
		{"HEAD", "/ping"}, {"GET", "/principal"},
		{"GET", "/release/v42"},
	} {
		if n := allocs(t, app, tc.method, tc.path); n != 0 {
			t.Errorf("%s %s: %v allocs/op, want 0", tc.method, tc.path, n)
		}
	}
	// Envelope + 404 envelope: no allocations beyond the response itself.
	app.GET("/json", func(c *Context) error { return c.OK("pong") })
	for _, p := range []string{"/json", "/missing"} {
		if n := allocs(t, app, "GET", p); n > 0 {
			t.Errorf("%s: %v allocs/op, want 0", p, n)
		}
	}
}

func TestWideFanOutBuckets(t *testing.T) {
	app := New()
	names := []string{"alpha", "apple", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "theta", "iota", "kappa", "lambda", "avocado"}
	for _, n := range names {
		app.GET("/"+n, func(c *Context) error { return c.String(200, c.RoutePattern()) })
	}
	for _, n := range names {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/"+n, nil))
		if w.Body.String() != "/"+n {
			t.Errorf("/%s -> %q", n, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/aardvark", nil))
	if w.Code != 404 {
		t.Errorf("miss -> %d", w.Code)
	}
}

func TestStateMaterializesForUseCases(t *testing.T) {
	app := New()
	app.GET("/", func(c *Context) error {
		c.SetIdentity(Identity{RequestID: "r1"})
		c.SetPrincipal(42)
		c.SetClientIP("203.0.113.1")
		ctx := c.Context() // what a use case receives
		p, ok := PrincipalFrom[int](ctx)
		if !ok || p != 42 || RequestIDFrom(ctx) != "r1" || ClientIPFrom(ctx) != "203.0.113.1" {
			t.Errorf("state not visible: %v %v %q %q", p, ok, RequestIDFrom(ctx), ClientIPFrom(ctx))
		}
		// Later changes are layered on top.
		c.SetPrincipal(43)
		if p, _ := PrincipalFrom[int](c.Context()); p != 43 {
			t.Errorf("updated principal = %d", p)
		}
		return nil
	})
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

func TestCopyIsDetached(t *testing.T) {
	app := New()
	done := make(chan *Context, 1)
	route := app.GET("/x/{id}", func(c *Context) error {
		c.SetPrincipal("u1")
		c.Set("k", "v")
		if c.Param("id") == "7" {
			done <- c.Copy()
		}
		return c.NoContent(204)
	})
	app.GET("/other", func(c *Context) error { return c.NoContent(204) })
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x/7", nil))
	// Reuse the pooled context for another request.
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/other", nil))
	cp := <-done
	p, _ := Principal[string](cp)
	v, _ := Value[string](cp, "k")
	if cp.Param("id") != "7" || p != "u1" || v != "v" || cp.Context().Err() != nil {
		t.Fatalf("copy = id %q principal %q value %q err %v", cp.Param("id"), p, v, cp.Context().Err())
	}
	if cp.Route() != route || cp.RoutePattern() != "/x/{id}" {
		t.Fatalf("copy lost original route metadata: %q", cp.RoutePattern())
	}
	if err := cp.OK("ignored"); err != nil { // writes are discarded, not panics
		t.Fatal(err)
	}
	_ = time.Now
}
