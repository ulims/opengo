package middleware_test

import (
	"compress/gzip"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func TestGzip(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.Gzip())
	big := strings.Repeat("opengo ", 500)
	app.GET("/big", func(c *opengo.Context) error { return c.OK(big) })
	app.GET("/small", func(c *opengo.Context) error { return c.OK("hi") })
	app.GET("/png", func(c *opengo.Context) error { return c.Blob(200, "image/png", []byte(big)) })
	app.GET("/fail", func(c *opengo.Context) error { return opengo.Conflict(big) })
	app.GET("/sse", func(c *opengo.Context) error { return c.SSE().Send(opengo.SSEvent{Data: big}) })

	req := func(path string, gz bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if gz {
			r.Header.Set("Accept-Encoding", "br, gzip;q=0.8")
		}
		return serve(app, r)
	}
	w := req("/big", true)
	if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("big not compressed: %v", w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !strings.Contains(string(plain), `"data":"opengo opengo`) {
		t.Fatalf("bad gzip body: %.80s", plain)
	}
	if w := req("/fail", true); w.Code != 409 || w.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("errors must be compressed too: %d %v", w.Code, w.Header())
	}
	for _, p := range []string{"/small", "/png", "/sse"} {
		if w := req(p, true); w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s must not be compressed", p)
		}
	}
	if w := req("/big", false); w.Header().Get("Content-Encoding") != "" || !strings.Contains(w.Body.String(), "opengo") {
		t.Error("client without gzip got compressed body")
	}
	r := httptest.NewRequest("GET", "/big", nil)
	r.Header.Set("Accept-Encoding", "gzip;q=0")
	if w := serve(app, r); w.Header().Get("Content-Encoding") != "" {
		t.Error("q=0 must disable gzip")
	}
}

func TestRateLimit(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	app := opengo.New()
	app.Use(middleware.RateLimit(middleware.RateLimitConfig{
		Limit: 2, Window: time.Second, Now: func() time.Time { return now },
	}))
	app.GET("/", func(c *opengo.Context) error { return c.NoContent(204) })

	hit := func(ip string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = ip + ":1234"
		return serve(app, r)
	}
	if w := hit("1.1.1.1"); w.Code != 204 || w.Header().Get("X-RateLimit-Remaining") != "1" {
		t.Fatalf("1st: %d %v", w.Code, w.Header())
	}
	hit("1.1.1.1")
	w := hit("1.1.1.1")
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "TOO_MANY_REQUESTS") {
		t.Fatalf("3rd: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := hit("2.2.2.2"); w.Code != 204 {
		t.Fatal("other clients must not be limited")
	}
	now = now.Add(600 * time.Millisecond) // refills 1.2 tokens
	if w := hit("1.1.1.1"); w.Code != 204 {
		t.Fatalf("after refill: %d", w.Code)
	}
}

func TestBasicAuth(t *testing.T) {
	app := opengo.New()
	app.GET("/internal/stats", func(c *opengo.Context) error {
		p, _ := opengo.Principal[middleware.BasicPrincipal](c)
		return c.String(200, p.Username)
	}, middleware.BasicAuth("ops", map[string]string{"admin": "s3cret"}))

	r := httptest.NewRequest("GET", "/internal/stats", nil)
	r.SetBasicAuth("admin", "s3cret")
	if w := serve(app, r); w.Body.String() != "admin" {
		t.Fatalf("valid: %d %q", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("GET", "/internal/stats", nil)
	r.SetBasicAuth("admin", "wrong")
	if w := serve(app, r); w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), `realm="ops"`) {
		t.Fatalf("invalid: %d %v", w.Code, w.Header())
	}
}
