package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func serveReq(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestETag(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.ETag())
	app.GET("/page", func(c *opengo.Context) error { return c.String(200, "hello") })
	app.GET("/versioned", func(c *opengo.Context) error {
		c.SetHeader("ETag", `"v42"`)
		return c.String(200, "row")
	})
	app.GET("/missing", func(c *opengo.Context) error { return opengo.NotFoundMessage("no such page") })
	app.GET("/stream", func(c *opengo.Context) error {
		c.SetHeader("Content-Type", "text/plain")
		_, _ = c.Writer().Write([]byte("a"))
		c.Response().Flush()
		_, _ = c.Writer().Write([]byte("b"))
		return nil
	})
	app.POST("/page", func(c *opengo.Context) error { return c.String(200, "posted") })

	first := serveReq(app, httptest.NewRequest("GET", "/page", nil))
	tag := first.Header().Get("ETag")
	if first.Code != 200 || first.Body.String() != "hello" || !strings.HasPrefix(tag, `W/"`) {
		t.Fatalf("first: %d %q etag=%q", first.Code, first.Body.String(), tag)
	}
	for _, inm := range []string{tag, strings.TrimPrefix(tag, "W/"), `"other", ` + tag, "*"} {
		req := httptest.NewRequest("GET", "/page", nil)
		req.Header.Set("If-None-Match", inm)
		rec := serveReq(app, req)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != tag || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("If-None-Match %q: %d body=%q", inm, rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest("GET", "/page", nil)
	req.Header.Set("If-None-Match", `"stale"`)
	if rec := serveReq(app, req); rec.Code != 200 || rec.Body.String() != "hello" {
		t.Fatalf("stale tag must get the body: %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/versioned", nil)
	req.Header.Set("If-None-Match", `"v42"`)
	if rec := serveReq(app, req); rec.Code != 304 || rec.Header().Get("ETag") != `"v42"` {
		t.Fatalf("handler ETag: %d %q", rec.Code, rec.Header().Get("ETag"))
	}
	if rec := serveReq(app, httptest.NewRequest("GET", "/missing", nil)); rec.Code != 404 || rec.Header().Get("ETag") != "" {
		t.Fatalf("404 must pass through untagged: %d %q", rec.Code, rec.Header().Get("ETag"))
	}
	if rec := serveReq(app, httptest.NewRequest("GET", "/stream", nil)); rec.Body.String() != "ab" || rec.Header().Get("ETag") != "" {
		t.Fatalf("stream: %q etag=%q", rec.Body.String(), rec.Header().Get("ETag"))
	}
	if rec := serveReq(app, httptest.NewRequest("POST", "/page", nil)); rec.Header().Get("ETag") != "" {
		t.Fatal("POST must not be tagged")
	}

	strong := opengo.New()
	strong.Use(middleware.ETag(middleware.ETagConfig{Strong: true, MaxBody: 4}))
	strong.GET("/s", func(c *opengo.Context) error { return c.String(200, "abc") })
	strong.GET("/big", func(c *opengo.Context) error { return c.String(200, "too long for the buffer") })
	if tag := serveReq(strong, httptest.NewRequest("GET", "/s", nil)).Header().Get("ETag"); !strings.HasPrefix(tag, `"`) {
		t.Fatalf("strong tag = %q", tag)
	}
	if rec := serveReq(strong, httptest.NewRequest("GET", "/big", nil)); rec.Header().Get("ETag") != "" || rec.Body.String() != "too long for the buffer" {
		t.Fatalf("over MaxBody must stream untagged: %q %q", rec.Header().Get("ETag"), rec.Body.String())
	}
}

func TestCSRF(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.CSRF())
	app.GET("/form", func(c *opengo.Context) error { return c.String(200, middleware.CSRFToken(c)) })
	app.POST("/form", func(c *opengo.Context) error { return c.String(200, "ok") })

	rec := serveReq(app, httptest.NewRequest("GET", "/form", nil))
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "_csrf" || cookies[0].Value != rec.Body.String() || len(cookies[0].Value) < 32 {
		t.Fatalf("GET must issue a token cookie and expose it: %v %q", cookies, rec.Body.String())
	}
	token := cookies[0].Value

	post := func(header, form string, cookie bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/form", strings.NewReader(form))
		if form != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if header != "" {
			req.Header.Set("X-CSRF-Token", header)
		}
		if cookie {
			req.AddCookie(&http.Cookie{Name: "_csrf", Value: token})
		}
		return serveReq(app, req)
	}
	if rec := post("", "", true); rec.Code != 403 || !strings.Contains(rec.Body.String(), middleware.CodeCSRFInvalid) {
		t.Fatalf("no token: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post("wrong"+token[5:], "", true); rec.Code != 403 {
		t.Fatalf("wrong token: %d", rec.Code)
	}
	if rec := post(token, "", false); rec.Code != 403 {
		t.Fatalf("no cookie: %d", rec.Code)
	}
	if rec := post(token, "", true); rec.Code != 200 {
		t.Fatalf("header token: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post("", "_csrf="+url.QueryEscape(token), true); rec.Code != 200 {
		t.Fatalf("form token: %d %s", rec.Code, rec.Body.String())
	}
	// A GET with a valid cookie keeps the same token.
	req := httptest.NewRequest("GET", "/form", nil)
	req.AddCookie(&http.Cookie{Name: "_csrf", Value: token})
	if rec := serveReq(app, req); rec.Body.String() != token || len(rec.Result().Cookies()) != 0 {
		t.Fatal("existing token must be reused")
	}
}

func TestCrossOrigin(t *testing.T) {
	app := opengo.New()
	app.Use(middleware.CrossOrigin("https://admin.example.com"))
	app.POST("/x", func(c *opengo.Context) error { return c.String(200, "ok") })
	for _, tc := range []struct {
		hdr  map[string]string
		want int
	}{
		{nil, 200}, // non-browser client
		{map[string]string{"Sec-Fetch-Site": "same-origin"}, 200},
		{map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{map[string]string{"Origin": "https://evil.example"}, 403},
		{map[string]string{"Origin": "https://admin.example.com", "Sec-Fetch-Site": "cross-site"}, 200},
	} {
		req := httptest.NewRequest("POST", "http://api.example.com/x", nil)
		for k, v := range tc.hdr {
			req.Header.Set(k, v)
		}
		if rec := serveReq(app, req); rec.Code != tc.want {
			t.Errorf("%v: %d, want %d", tc.hdr, rec.Code, tc.want)
		}
	}
}

func TestBodyLimitPerRoute(t *testing.T) {
	app := opengo.New(opengo.Config{BodyLimit: 16})
	echo := func(c *opengo.Context) error {
		var v map[string]string
		if err := c.Bind(&v); err != nil {
			return err
		}
		return c.String(200, v["k"])
	}
	app.POST("/upload", echo, middleware.BodyLimit(1*middleware.MB)) // raise
	app.POST("/tiny", echo, middleware.BodyLimit(8))                 // lower
	app.POST("/raw", func(c *opengo.Context) error {                 // plain net/http reader
		_, err := c.Request().Body.Read(make([]byte, 64))
		if err != nil && err.Error() == "http: request body too large" {
			return opengo.ErrPayloadTooLarge
		}
		return c.String(200, "read")
	}, middleware.BodyLimit(4))
	body := `{"k":"` + strings.Repeat("a", 200) + `"}`
	jsonReq := func(path, b string, chunked bool) *http.Request {
		req := httptest.NewRequest("POST", path, strings.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if chunked {
			req.ContentLength = -1
		}
		return req
	}
	if rec := serveReq(app, jsonReq("/upload", body, false)); rec.Code != 200 {
		t.Fatalf("raised limit: %d %s", rec.Code, rec.Body.String())
	}
	if rec := serveReq(app, jsonReq("/tiny", body, false)); rec.Code != 413 {
		t.Fatalf("declared length over limit: %d", rec.Code)
	}
	if rec := serveReq(app, jsonReq("/tiny", body, true)); rec.Code != 413 {
		t.Fatalf("chunked over limit: %d", rec.Code)
	}
	if rec := serveReq(app, jsonReq("/raw", "0123456789", true)); rec.Code != 413 {
		t.Fatalf("net/http reader over limit: %d %s", rec.Code, rec.Body.String())
	}
}

func TestClientIPWithConfig(t *testing.T) {
	ipOf := func(cfg middleware.ClientIPConfig, remote string, hdr map[string]string) string {
		app := opengo.New()
		app.Use(middleware.ClientIPWithConfig(cfg))
		app.GET("/", func(c *opengo.Context) error { return c.String(200, c.RealIP()) })
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = remote
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		return serveReq(app, req).Body.String()
	}
	proxies := []string{"10.0.0.0/8"}
	for _, tc := range []struct {
		name   string
		cfg    middleware.ClientIPConfig
		remote string
		hdr    map[string]string
		want   string
	}{
		{"xff default", middleware.ClientIPConfig{TrustedProxies: proxies}, "10.0.0.1:1", map[string]string{"X-Forwarded-For": "1.1.1.1, 2.2.2.2, 10.0.0.5"}, "2.2.2.2"},
		{"untrusted peer ignores headers", middleware.ClientIPConfig{TrustedProxies: proxies}, "8.8.8.8:1", map[string]string{"X-Forwarded-For": "1.1.1.1"}, "8.8.8.8"},
		{"forwarded rfc7239", middleware.ClientIPConfig{TrustedProxies: proxies, Headers: []string{"Forwarded"}}, "10.0.0.1:1",
			map[string]string{"Forwarded": `for=192.0.2.60;proto=http, for="[2001:db8:cafe::17]:4711"`}, "2001:db8:cafe::17"},
		{"x-real-ip fallback", middleware.ClientIPConfig{TrustedProxies: proxies, Headers: []string{"X-Forwarded-For", "X-Real-IP"}}, "10.0.0.1:1",
			map[string]string{"X-Real-IP": "3.3.3.3"}, "3.3.3.3"},
		{"platform header", middleware.ClientIPConfig{PlatformHeader: middleware.PlatformCloudflare}, "172.70.0.1:1",
			map[string]string{"CF-Connecting-IP": "4.4.4.4"}, "4.4.4.4"},
		{"bad platform value falls back", middleware.ClientIPConfig{PlatformHeader: middleware.PlatformCloudflare}, "172.70.0.1:1",
			map[string]string{"CF-Connecting-IP": "nope"}, "172.70.0.1"},
	} {
		if got := ipOf(tc.cfg, tc.remote, tc.hdr); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
