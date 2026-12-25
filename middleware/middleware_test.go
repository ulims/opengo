package middleware_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func serve(app http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestRequestIDFallbacksAndSanitizing(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.RequestID())
	app.GET("/", func(c *opengo.Context) error { return c.OK(c.Identity()) })

	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Trace-Id", "trace-1")
	w := serve(app, r)
	if w.Header().Get("X-Correlation-Id") != "trace-1" || w.Header().Get("X-Trace-Id") != "trace-1" {
		t.Fatalf("headers %v", w.Header())
	}
	if len(w.Header().Get("X-Request-Id")) != 36 {
		t.Fatalf("request id %q", w.Header().Get("X-Request-Id"))
	}
	var env opengo.APIResponse
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.CorrelationID != "trace-1" || env.RequestID != w.Header().Get("X-Request-Id") {
		t.Fatalf("envelope identity %+v", env)
	}

	r = httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Request-Id", "bad\nvalue")
	if got := serve(app, r).Header().Get("X-Request-Id"); got == "bad\nvalue" || len(got) != 36 {
		t.Fatalf("unsafe id kept: %q", got)
	}
}

func TestRecoverRendersEnvelope(t *testing.T) {
	var logs bytes.Buffer
	app := opengo.New(opengo.Config{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	app.Use(middleware.RequestID(), middleware.Recover())
	app.GET("/panic", func(c *opengo.Context) error { panic("kaboom") })

	w := serve(app, httptest.NewRequest("GET", "/panic", nil))
	if w.Code != 500 || !strings.Contains(w.Body.String(), "Unexpected server error") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "kaboom") || !strings.Contains(logs.String(), "kaboom") {
		t.Fatal("panic value must be logged, not returned")
	}
}

func TestLoggerSeesFinalStatus(t *testing.T) {
	var logs bytes.Buffer
	app := opengo.New()
	app.Use(middleware.Logger(middleware.LoggerConfig{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}))
	app.GET("/orders/{id}", func(c *opengo.Context) error { return opengo.NotFound("Order", c.Param("id")) })

	w := serve(app, httptest.NewRequest("GET", "/orders/9", nil))
	if w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
	var rec map[string]any
	_ = json.Unmarshal(logs.Bytes(), &rec)
	if rec["status"] != float64(404) || rec["route"] != "/orders/{id}" || rec["level"] != "WARN" {
		t.Fatalf("log %v", rec)
	}
}

func TestTimeoutAndTiming(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.Timing(), middleware.Timeout(20*time.Millisecond))
	app.GET("/slow", func(c *opengo.Context) error {
		select {
		case <-c.Context().Done():
			return c.Context().Err()
		case <-time.After(time.Second):
			return c.OK(nil)
		}
	})
	w := serve(app, httptest.NewRequest("GET", "/slow", nil))
	if w.Code != http.StatusGatewayTimeout {
		t.Fatalf("%d", w.Code)
	}
	if !strings.HasSuffix(w.Header().Get("X-Response-Time"), "ms") {
		t.Fatalf("X-Response-Time missing: %v", w.Header())
	}

	r := httptest.NewRequest("GET", "/slow", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Connection", "Upgrade")
	ctxApp := opengo.New()
	ctxApp.Use(middleware.Timeout(time.Millisecond))
	ctxApp.GET("/slow", func(c *opengo.Context) error {
		if _, ok := c.Context().Deadline(); ok {
			return errors.New("websocket must not get a deadline")
		}
		return c.NoContent(204)
	})
	if w := serve(ctxApp, r); w.Code != 204 {
		t.Fatalf("ws: %d", w.Code)
	}
}

func TestCORS(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.CORS(middleware.CORSConfig{
		AllowOrigins:     []string{"https://app.example.com", "https://*.example.test"},
		AllowCredentials: true,
	}))
	app.GET("/x", func(c *opengo.Context) error { return c.NoContent(204) })

	pre := httptest.NewRequest("OPTIONS", "/x", nil)
	pre.Header.Set("Origin", "https://admin.example.test")
	pre.Header.Set("Access-Control-Request-Method", "GET")
	w := serve(app, pre)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "https://admin.example.test" {
		t.Fatalf("preflight %d %v", w.Code, w.Header())
	}

	for _, origin := range []string{"https://unrelated.test", "https://example.test", "https://notexample.test"} {
		r := httptest.NewRequest("GET", "/x", nil)
		r.Header.Set("Origin", origin)
		if got := serve(app, r).Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("origin %s allowed: %q", origin, got)
		}
	}
}

func TestClientIP(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.ClientIP("10.0.0.0/8"))
	app.GET("/", func(c *opengo.Context) error { return c.String(200, c.RealIP()) })

	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.1.2.3:5555"
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.9, 10.0.0.7")
	if got := serve(app, r).Body.String(); got != "203.0.113.9" {
		t.Fatalf("trusted peer: %q", got)
	}

	r = httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "198.51.100.4:5555"
	r.Header.Set("X-Forwarded-For", "1.1.1.1")
	if got := serve(app, r).Body.String(); got != "198.51.100.4" {
		t.Fatalf("spoofed XFF accepted: %q", got)
	}
}

type principal struct {
	UserID string
	Roles  []string
}

func TestAuthOptionalPublicAndRoles(t *testing.T) {
	authenticate := func(c *opengo.Context) (any, error) {
		switch c.Header("Authorization") {
		case "Bearer admin":
			return principal{UserID: "u1", Roles: []string{"admin"}}, nil
		case "Bearer customer":
			return principal{UserID: "u2", Roles: []string{"customer"}}, nil
		}
		return nil, errors.New("bad token")
	}
	app := opengo.New()
	api := app.Group("/api")
	api.Use(middleware.Auth(middleware.AuthConfig{
		Authenticate: authenticate,
		Optional:     true,
		PublicRoutes: []middleware.PublicRoute{{Method: "GET", Path: "/api/stores/{id}"}},
	}))
	api.GET("/stores/{id}", func(c *opengo.Context) error { return c.NoContent(204) })
	api.GET("/feed", func(c *opengo.Context) error {
		if p, ok := opengo.PrincipalFrom[principal](c.Context()); ok {
			return c.String(200, p.UserID)
		}
		return c.String(200, "anon")
	})
	admin := api.Group("/admin",
		middleware.RequireRoles(func(p principal) []string { return p.Roles }, "admin"))
	admin.GET("/stats", func(c *opengo.Context) error { return c.NoContent(204) })

	req := func(path, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		return serve(app, r)
	}
	if w := req("/api/stores/1", "Bearer garbage"); w.Code != 204 {
		t.Errorf("public route with stale token: %d", w.Code)
	}
	if w := req("/api/feed", ""); w.Body.String() != "anon" {
		t.Errorf("anonymous: %q", w.Body.String())
	}
	if w := req("/api/feed", "Bearer garbage"); w.Code != 401 {
		t.Errorf("malformed credentials must fail closed: %d", w.Code)
	}
	if w := req("/api/feed", "Bearer customer"); w.Body.String() != "u2" {
		t.Errorf("principal: %q", w.Body.String())
	}
	if w := req("/api/admin/stats", ""); w.Code != 401 {
		t.Errorf("admin anon: %d", w.Code)
	}
	if w := req("/api/admin/stats", "Bearer customer"); w.Code != 403 {
		t.Errorf("admin customer: %d", w.Code)
	}
	if w := req("/api/admin/stats", "Bearer admin"); w.Code != 204 {
		t.Errorf("admin: %d", w.Code)
	}
}

func TestSecureAndBodyLimit(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.Secure(middleware.SecureConfig{HSTS: true}), middleware.BodyLimit(8))
	app.POST("/x", func(c *opengo.Context) error {
		var v map[string]any
		return c.BindBody(&v)
	})
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{"a":"0123456789"}`))
	w := serve(app, r)
	if w.Code != 413 {
		t.Fatalf("%d", w.Code)
	}
	if w.Header().Get("Strict-Transport-Security") == "" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers %v", w.Header())
	}
}

func TestHealthAndGracefulShutdown(t *testing.T) {
	app := opengo.New()
	dbUp := true
	app.Health(nil, opengo.HealthCheck{Name: "postgres", Check: func(ctx context.Context) error {
		if !dbUp {
			return errors.New("down")
		}
		return nil
	}})
	if w := serve(app, httptest.NewRequest("GET", "/health/readiness", nil)); w.Code != 200 {
		t.Fatalf("ready: %d", w.Code)
	}
	dbUp = false
	w := serve(app, httptest.NewRequest("GET", "/health/readiness", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "postgres unavailable") {
		t.Fatalf("not ready: %d %s", w.Code, w.Body)
	}

	ctx, cancel := context.WithCancel(context.Background())
	hookRan := false
	app.OnShutdown(func(context.Context) error { hookRan = true; return nil })
	done := make(chan error, 1)
	go func() { done <- app.StartContext(ctx, "127.0.0.1:0") }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil || !hookRan || !app.ShuttingDown() {
			t.Fatalf("shutdown err=%v hook=%v", err, hookRan)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown hung")
	}
}
