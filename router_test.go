package opengo_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
)

func do(t *testing.T, h http.Handler, method, target string, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) opengo.APIResponse {
	t.Helper()
	var env opengo.APIResponse
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return env
}

func text(s string) opengo.HandlerFunc {
	return func(c *opengo.Context) error { return c.String(200, s) }
}

func TestRouting(t *testing.T) {
	app := opengo.New()
	app.GET("/", text("root"))
	app.GET("/users/me", text("me"))
	app.GET("/users/{id}", func(c *opengo.Context) error { return c.String(200, "user:"+c.Param("id")) })
	app.PUT("/users/{id}", func(c *opengo.Context) error { return c.String(200, "put:"+c.Param("id")) })
	app.GET("/users/{userID}/posts/{postID:[0-9]+}", func(c *opengo.Context) error {
		return c.String(200, c.Param("userID")+"/"+c.Param("postID"))
	})
	app.GET("/users/{userID}/posts/{slug}", func(c *opengo.Context) error {
		return c.String(200, "slug:"+c.Param("slug"))
	})
	app.GET("/files/*", func(c *opengo.Context) error { return c.String(200, "file:"+c.Param("*")) })
	app.GET("/static/{path...}", func(c *opengo.Context) error { return c.String(200, "static:"+c.Param("path")) })

	cases := []struct{ method, path, want string }{
		{"GET", "/", "root"},
		{"GET", "/users/me", "me"},
		{"GET", "/users/me/", "me"},
		{"GET", "/users/42", "user:42"},
		{"PUT", "/users/me", "put:me"}, // backtracks from static "me" (GET only) to {id}
		{"GET", "/users/7/posts/99", "7/99"},
		{"GET", "/users/7/posts/hello", "slug:hello"},
		{"GET", "/files/a/b/c.txt", "file:a/b/c.txt"},
		{"GET", "/files", "file:"},
		{"GET", "/static/css/app.css", "static:css/app.css"},
		{"HEAD", "/users/42", ""},
	}
	for _, tc := range cases {
		w := do(t, app, tc.method, tc.path, "")
		if w.Code != 200 {
			t.Errorf("%s %s: status %d body %s", tc.method, tc.path, w.Code, w.Body)
			continue
		}
		if tc.method != "HEAD" && w.Body.String() != tc.want {
			t.Errorf("%s %s = %q, want %q", tc.method, tc.path, w.Body.String(), tc.want)
		}
	}
}

func TestRoutingBacktracksAcrossCapturedParameters(t *testing.T) {
	app := opengo.New()
	app.POST("/repos/literal/{discard}/deep/final", text("literal"))
	app.GET("/repos/{owner}/{repo}/deep/final", func(c *opengo.Context) error {
		if params := c.Params(); len(params) != 2 {
			t.Errorf("route retained parameters from a failed branch: %v", params)
		}
		return c.String(http.StatusOK, c.Param("owner")+"/"+c.Param("repo"))
	})
	app.GET("/repos/{rest...}", func(c *opengo.Context) error {
		if params := c.Params(); len(params) != 1 {
			t.Errorf("catch-all retained parameters from a failed branch: %v", params)
		}
		return c.String(http.StatusOK, c.Param("rest"))
	})

	for _, tc := range []struct{ method, path, want string }{
		{"POST", "/repos/literal/example/deep/final", "literal"},
		{"GET", "/repos/literal/example/deep/final", "literal/example"},
		{"GET", "/repos/literal/example/deep/final-extra", "literal/example/deep/final-extra"},
	} {
		w := do(t, app, tc.method, tc.path, "")
		if w.Code != http.StatusOK || w.Body.String() != tc.want {
			t.Errorf("%s %s: got %d %q, want 200 %q", tc.method, tc.path, w.Code, w.Body.String(), tc.want)
		}
	}
}

func TestNotFoundAndMethodNotAllowedUseEnvelope(t *testing.T) {
	app := opengo.New(opengo.Config{Version: "1.0.0", Environment: "test"})
	app.GET("/orders", text("ok"))
	app.POST("/orders", text("ok"))

	w := do(t, app, "GET", "/nope", "")
	if w.Code != 404 {
		t.Fatalf("status %d", w.Code)
	}
	env := decode(t, w)
	if env.Success || *env.ErrorCode != opengo.CodeRouteNotFound || env.Path != "/nope" || env.Version != "1.0.0" {
		t.Fatalf("bad 404 envelope: %+v", env)
	}

	w = do(t, app, "DELETE", "/orders", "")
	if w.Code != 405 {
		t.Fatalf("status %d", w.Code)
	}
	if got := w.Header().Get("Allow"); got != "GET, HEAD, OPTIONS, POST" {
		t.Fatalf("Allow = %q", got)
	}
	if *decode(t, w).ErrorCode != opengo.CodeMethodNotAllowed {
		t.Fatal("wrong code")
	}

	w = do(t, app, "OPTIONS", "/orders", "")
	if w.Code != 204 || w.Header().Get("Allow") == "" {
		t.Fatalf("OPTIONS: %d %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestRegexConstraint(t *testing.T) {
	app := opengo.New()
	app.GET("/orders/{id:[0-9]+}", text("num"))
	if w := do(t, app, "GET", "/orders/abc", ""); w.Code != 404 {
		t.Fatalf("expected 404, got %d", w.Code)
	}
	if w := do(t, app, "GET", "/orders/123", ""); w.Body.String() != "num" {
		t.Fatalf("got %q", w.Body.String())
	}
}

func TestGroupsAndMiddlewareOrder(t *testing.T) {
	app := opengo.New()
	var trace []string
	mark := func(name string) opengo.Middleware {
		return func(next opengo.HandlerFunc) opengo.HandlerFunc {
			return func(c *opengo.Context) error {
				trace = append(trace, name)
				return next(c)
			}
		}
	}
	app.Use(mark("global"))
	api := app.Group("/api", mark("api"))
	v1 := api.Group("/v1")
	v1.Use(mark("v1"))
	v1.Route("/orders", func(r opengo.Router) {
		r.GET("/{id}", func(c *opengo.Context) error {
			trace = append(trace, "handler:"+c.RoutePattern())
			return c.NoContent(204)
		}, mark("route"))
	})

	w := do(t, app, "GET", "/api/v1/orders/9", "")
	if w.Code != 204 {
		t.Fatalf("status %d", w.Code)
	}
	got := strings.Join(trace, ",")
	want := "global,api,v1,route,handler:/api/v1/orders/{id}"
	if got != want {
		t.Fatalf("trace = %s, want %s", got, want)
	}

	// Global middleware also wraps 404s.
	trace = nil
	do(t, app, "GET", "/missing", "")
	if strings.Join(trace, ",") != "global" {
		t.Fatalf("404 trace = %v", trace)
	}
}

func TestDuplicateRoutePanics(t *testing.T) {
	app := opengo.New()
	app.GET("/x", text("a"))
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	app.GET("/x/", text("b"))
}

func TestHandleMethodPatternAndStdHandlers(t *testing.T) {
	app := opengo.New()
	// A registration helper can accept any router with HandleFunc.
	var mux interface {
		HandleFunc(pattern string, handler http.HandlerFunc)
	} = app
	mux.HandleFunc("GET /health/liveness", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("alive"))
	})
	app.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(opengo.URLParam(r, "id") + "@" + opengo.RoutePattern(r)))
	})

	if w := do(t, app, "GET", "/health/liveness", ""); w.Body.String() != "alive" {
		t.Fatalf("got %q", w.Body.String())
	}
	if w := do(t, app, "POST", "/health/liveness", ""); w.Code != 405 {
		t.Fatalf("got %d", w.Code)
	}
	if w := do(t, app, "GET", "/items/5", ""); w.Body.String() != "5@/items/{id}" {
		t.Fatalf("got %q", w.Body.String())
	}
}

func TestMount(t *testing.T) {
	app := opengo.New()
	app.Mount("/internal/dash", http.StripPrefix("/internal/dash", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("dash:" + r.URL.Path))
	})))

	sub := opengo.New()
	sub.GET("/orgs/{org}", func(c *opengo.Context) error {
		return c.String(200, c.Param("tenant")+"/"+c.Param("org"))
	})
	app.Mount("/t/{tenant}", sub)

	if w := do(t, app, "GET", "/internal/dash/stats", ""); w.Body.String() != "dash:/stats" {
		t.Fatalf("got %q", w.Body.String())
	}
	if w := do(t, app, "POST", "/internal/dash", ""); w.Body.String() != "dash:" {
		t.Fatalf("got %q", w.Body.String())
	}
	if w := do(t, app, "GET", "/t/acme/orgs/eng", ""); w.Body.String() != "acme/eng" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	if w := do(t, app, "GET", "/t/acme/nope", ""); w.Code != 404 {
		t.Fatalf("got %d", w.Code)
	}
}

func TestStdMiddlewareInterop(t *testing.T) {
	app := opengo.New()
	var seenStatus int
	// A chi-style metrics middleware that wraps the writer.
	app.UseHTTP(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			seenStatus = rec.status
		})
	})
	app.GET("/fail", func(c *opengo.Context) error { return opengo.Conflict("already exists") })

	w := do(t, app, "GET", "/fail", "")
	if w.Code != 409 || seenStatus != 409 {
		t.Fatalf("code=%d seen=%d", w.Code, seenStatus)
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func TestRoutesListing(t *testing.T) {
	app := opengo.New()
	app.GET("/b", text(""))
	app.POST("/a/{id}", text(""))
	rs := app.Routes()
	if len(rs) != 2 || rs[0].Pattern != "/a/{id}" || rs[1].Method != "GET" {
		t.Fatalf("routes = %+v", rs)
	}
}

func BenchmarkStaticRoute(b *testing.B) {
	app := opengo.New()
	app.GET("/api/v1/health", func(c *opengo.Context) error { return c.NoContent(204) })
	r := httptest.NewRequest("GET", "/api/v1/health", nil)
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		app.ServeHTTP(w, r)
	}
}

func BenchmarkParamRoute(b *testing.B) {
	app := opengo.New()
	app.GET("/api/v1/stores/{storeID}/products/{productID}", func(c *opengo.Context) error {
		_ = c.Param("productID")
		return c.NoContent(204)
	})
	r := httptest.NewRequest("GET", "/api/v1/stores/s1/products/p1", nil)
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		app.ServeHTTP(w, r)
	}
}
