package opengo

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPrefixedParametersAndQuery(t *testing.T) {
	app := New()
	app.GET("/pkg/vNext", func(c *Context) error { return c.String(200, "static") })
	app.GET("/pkg/{fallback}", func(c *Context) error { return c.String(200, "param:"+c.Param("fallback")) })
	app.GET("/pkg/v{tag}", func(c *Context) error { return c.String(200, "prefix:"+c.Param("tag")) })
	app.GET("/pkg/version{tag}", func(c *Context) error { return c.String(200, "long:"+c.Param("tag")) })
	number := func(c *Context) error { return c.String(200, "regex:"+c.Param("id")) }
	app.GET("/pkg/v{id:[0-9]+}", number).Name("pkg.version")
	app.POST("/pkg/v{id:[0-9]+}", number)
	app.QUERY("/pkg/v{id:[0-9]+}", number)
	app.PATCH("/pkg/{other}", func(c *Context) error { return c.String(200, c.Param("other")) })
	app.GET("/pkg/*", func(c *Context) error { return c.String(200, c.Param("*")) })
	app.GET("/overlap/v{id}/first", number)
	app.GET("/overlap/{fallback}/second", func(c *Context) error { return c.String(200, c.Param("fallback")+":"+c.Param("id")) })

	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/pkg/vNext", "static"},
		{"GET", "/pkg/v123", "regex:123"},
		{"GET", "/pkg/versionBeta", "long:Beta"},
		{"GET", "/pkg/vBeta", "prefix:Beta"},
		{"GET", "/pkg/v", "param:v"},
		{"GET", "/pkg/v/rest", "v/rest"},
		{"PATCH", "/pkg/v23", "v23"},
		{MethodQuery, "/pkg/v23", "regex:23"},
		{"GET", "/overlap/v12/second", "v12:"},
	} {
		rec := routeRequest(app, tc.method, tc.path)
		if rec.Code != 200 || rec.Body.String() != tc.want {
			t.Errorf("%s %s: status %d, body %q", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
	for _, method := range []string{"OPTIONS", "PUT"} {
		rec := routeRequest(app, method, "/pkg/v23")
		if allow := rec.Header().Get("Allow"); allow != "GET, HEAD, OPTIONS, PATCH, POST, QUERY" {
			t.Errorf("%s Allow = %q", method, allow)
		}
	}
	if got := app.MustURL("pkg.version", "id", "42/3"); got != "/pkg/v42%2F3" {
		t.Errorf("named route URL = %q", got)
	}
	spec, err := json.Marshal(app.OpenAPI(OpenAPIConfig{}))
	if err != nil || !strings.Contains(string(spec), `"/pkg/v{id}"`) ||
		!strings.Contains(string(spec), `"x-query"`) ||
		!strings.Contains(string(spec), `"pattern":"^(?:[0-9]+)$"`) {
		t.Errorf("OpenAPI = %s, %v", spec, err)
	}
}

func TestRouteRedirectsAndMethodFallback(t *testing.T) {
	app := New(Config{
		RedirectTrailingSlash: true, RedirectFixedPath: true,
		DisableMethodNotAllowed: true,
	})
	var middlewareCalls int
	app.Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) error {
			middlewareCalls++
			return next(c)
		}
	})
	app.GET("/API/Version{id}/", func(c *Context) error { return c.String(200, c.Param("id")) })
	app.POST("/submit", func(c *Context) error { return c.NoContent(204) })
	app.Group("/group").GET("/", func(c *Context) error { return c.NoContent(204) }).Name("group")
	app.NoRoute(func(c *Context) error { return c.String(404, "custom 404") })
	app.NoMethod(func(c *Context) error { return c.String(405, "custom 405") })
	for _, tc := range []struct {
		method, path string
		status       int
		location     string
	}{
		{"GET", "/API/VersionABC?q=a%2Fb", 301, "/API/VersionABC/?q=a%2Fb"},
		{"GET", "/api/./VERSIONAbC?x=1&x=2", 301, "/API/VersionAbC/?x=1&x=2"},
		{"GET", "/API/VersionABC/", 200, ""},
		{"POST", "/submit/", 307, "/submit"},
		{"GET", "/group?", 301, "/group/?"},
		{"DELETE", "/API/VersionABC/", 404, ""},
		{"OPTIONS", "/API/VersionABC/", 204, ""},
	} {
		rec := routeRequest(app, tc.method, tc.path)
		if rec.Code != tc.status || rec.Header().Get("Location") != tc.location {
			t.Errorf("%s %s: status %d, Location %q", tc.method, tc.path, rec.Code, rec.Header().Get("Location"))
		}
		if tc.status == 404 && (rec.Body.String() != "custom 404" || rec.Header().Get("Allow") != "") {
			t.Errorf("wrong-method fallback: %s %v", rec.Body, rec.Header())
		}
		if tc.status == 204 && tc.method == "OPTIONS" && rec.Header().Get("Allow") != "GET, HEAD, OPTIONS" {
			t.Errorf("automatic OPTIONS Allow = %q", rec.Header().Get("Allow"))
		}
	}
	if middlewareCalls != 7 || app.MustURL("group") != "/group/" {
		t.Fatalf("middleware calls = %d; named group URL = %s", middlewareCalls, app.MustURL("group"))
	}
	fallback := New(Config{RedirectTrailingSlash: true})
	fallback.GET("/*", func(c *Context) error { return c.String(200, "local") })
	rec := routeRequest(fallback, "GET", "http://local.test//external.test/")
	if rec.Code != 200 || rec.Header().Get("Location") != "" {
		t.Errorf("authority-relative redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if loc := redirectLocation("/%2fexternal.test/invalid raw path", &url.URL{}); loc != "" {
		t.Errorf("authority-relative redirect after re-escaping: %q", loc)
	}
}

func TestEscapedRoutesAndRedirectsThroughMount(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{UseRawPath: true}, "A/B"},
		{Config{UseEscapedPath: true}, "A/B"},
		{Config{UseRawPath: true, UseEscapedPath: true, KeepEscapedPathValues: true}, "A%2fB"},
	} {
		app := New(tc.cfg)
		app.GET("/docs/{id}", func(c *Context) error { return c.String(200, c.Param("id")) })
		rec := routeRequest(app, "GET", "/docs/A%2fB")
		if rec.Code != 200 || rec.Body.String() != tc.want {
			t.Errorf("escaped path: status %d, body %q, want %q", rec.Code, rec.Body, tc.want)
		}
	}
	app := New(Config{UseEscapedPath: true, KeepEscapedPathValues: true})
	app.GET("/docs/{id}", func(c *Context) error { return c.String(200, c.Param("id")) })
	if rec := routeRequest(app, "GET", "/docs/a%25b"); rec.Code != 200 || rec.Body.String() != "a%25b" {
		t.Errorf("canonical escaped path without RawPath: %d %q", rec.Code, rec.Body)
	}
	parent := New(Config{UseEscapedPath: true})
	child := New(Config{UseEscapedPath: true, KeepEscapedPathValues: true, RedirectTrailingSlash: true, RedirectFixedPath: true})
	child.GET("/Docs/{id}/", func(c *Context) error { return c.String(200, c.Param("id")) })
	parent.Mount("/api/{tenant}", child)
	for _, tc := range []struct {
		path     string
		status   int
		location string
	}{
		{"/api/a%2Fb/Docs/id%2fZ?mode=raw", 301, "/api/a%2Fb/Docs/id%2fZ/?mode=raw"},
		{"/api/a%2Fb/docs/id%2fZ", 301, "/api/a%2Fb/Docs/id%2fZ/"},
		{"/api/a%2Fb/Docs/id%2fZ/", 200, ""},
	} {
		rec := routeRequest(parent, "GET", tc.path)
		if rec.Code != tc.status || rec.Header().Get("Location") != tc.location ||
			tc.status == 200 && rec.Body.String() != "id%2fZ" {
			t.Errorf("%s: status %d, Location %q, body %q", tc.path, rec.Code, rec.Header().Get("Location"), rec.Body)
		}
	}
}

func TestRedispatchPreservesRequestAndMiddlewareScopes(t *testing.T) {
	app := New(Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	var calls []string
	app.Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) error {
			calls = append(calls, "app:"+c.RoutePattern())
			c.SetIdentity(Identity{RequestID: "original"})
			err := next(c)
			calls = append(calls, "after:"+c.RoutePattern()+":"+c.Query("q"))
			return err
		}
	})
	app.UseHTTP(func(next http.Handler) http.Handler { return next })
	app.POST("/old/{source}", func(c *Context) error {
		calls = append(calls, "source:"+c.Param("source"))
		if _, err := c.Body(); err != nil {
			return err
		}
		return c.Redispatch("/new/23?q=target")
	})
	dest := app.Group("/new", func(next HandlerFunc) HandlerFunc {
		return func(c *Context) error {
			calls = append(calls, "group:"+c.Param("item"))
			return next(c)
		}
	})
	dest.HandleFunc("POST /{item}", func(w http.ResponseWriter, r *http.Request) {
		c := FromRequest(r)
		if r.PathValue("source") != "" || r.PathValue("item") != "23" ||
			c.RequestID() != "original" || c.Query("q") != "target" || r.RequestURI != "/new/23?q=target" {
			t.Errorf("redispatched request: %s, source=%q, item=%q, id=%q", r.RequestURI, r.PathValue("source"), r.PathValue("item"), c.RequestID())
		}
		b, err := c.Body()
		if err != nil || string(b) != "shared" {
			t.Errorf("cached body = %q, %v", b, err)
		}
		_, _ = io.WriteString(w, "destination")
	})
	app.GET("/loop", func(c *Context) error { return c.Redispatch("/loop") })
	app.GET("/invalid", func(c *Context) error { return c.Redispatch("//other.example/") })
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("POST", "/old/12?q=source", strings.NewReader("shared")))
	if rec.Code != 200 || rec.Body.String() != "destination" ||
		strings.Join(calls, ",") != "app:/old/{source},source:12,group:23,after:/old/{source}:source" {
		t.Errorf("status %d, response %q, calls %v", rec.Code, rec.Body, calls)
	}
	for _, tc := range []struct {
		path   string
		status int
	}{{"/loop", 508}, {"/invalid", 400}} {
		if rec := routeRequest(app, "GET", tc.path); rec.Code != tc.status {
			t.Errorf("%s returned %d, want %d: %s", tc.path, rec.Code, tc.status, rec.Body)
		}
	}
}

func routeRequest(app *App, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}
