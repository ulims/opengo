package middleware_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func TestProxyAndOriginBasicAuthAreIndependent(t *testing.T) {
	app := opengo.New()
	app.GET("/", func(c *opengo.Context) error {
		origin, ok := opengo.Principal[middleware.BasicPrincipal](c)
		proxy, proxyOK := middleware.ProxyPrincipal(c)
		if !ok || !proxyOK {
			t.Fatal("missing authenticated principal")
		}
		return c.String(200, origin.Username+"/"+proxy.Username)
	}, middleware.BasicAuthForProxy("Upstream", map[string]string{"proxy": "pass"}),
		middleware.BasicAuth("Website", map[string]string{"origin": "secret"}))

	for _, tc := range []struct {
		status int
		proxy  string
		origin bool
	}{
		{407, "", true},
		{407, "bad", true},
		{401, "pass", false},
		{200, "pass", true},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		if tc.proxy != "" {
			req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("proxy:"+tc.proxy)))
		}
		if tc.origin {
			req.SetBasicAuth("origin", "secret")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%+v: %d %q", tc, rec.Code, rec.Body)
		}
		switch tc.status {
		case 407:
			if !strings.Contains(rec.Header().Get("Proxy-Authenticate"), `realm="Upstream"`) ||
				rec.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("proxy challenge headers = %v", rec.Header())
			}
		case 401:
			if !strings.Contains(rec.Header().Get("WWW-Authenticate"), `realm="Website"`) ||
				rec.Header().Get("Proxy-Authenticate") != "" {
				t.Errorf("origin challenge headers = %v", rec.Header())
			}
		case 200:
			if rec.Body.String() != "origin/proxy" {
				t.Errorf("principals = %q", rec.Body)
			}
		}
	}
}

func TestTrustedUnixSocketAndConsoleFormatters(t *testing.T) {
	cases := []struct {
		trust bool
		want  string
	}{{false, "http"}, {true, "https"}}
	for _, tc := range cases {
		app := opengo.New()
		app.Use(middleware.ClientIPWithConfig(middleware.ClientIPConfig{
			TrustUnixSocket: tc.trust, TrustForwardedScheme: true, LegacyForwardedSchemeHeaders: true,
		}))
		app.GET("/", func(c *opengo.Context) error { return c.String(200, c.Scheme()) })
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "@"
		r.Header.Set("X-Forwarded-Ssl", "on")
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "/tmp/opengo.sock", Net: "unix"}))
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("trusted socket=%v: %d %q", tc.trust, w.Code, w.Body)
		}
	}
	var custom, colored bytes.Buffer
	app := opengo.New()
	app.Use(middleware.Logger(middleware.LoggerConfig{Output: &custom, IncludeQuery: true,
		Formatter: func(entry middleware.LogEntry) string {
			if entry.Status != 204 || entry.Query != "q=1" || entry.Context.Path() != "/status" {
				t.Errorf("entry = %+v", entry)
			}
			return "formatted\n"
		},
	}), middleware.Logger(middleware.LoggerConfig{Output: &colored, Color: true}))
	app.GET("/status", func(c *opengo.Context) error { return c.NoContent(204) })
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/status?q=1", nil))
	if custom.String() != "formatted\n" || !strings.Contains(colored.String(), "\x1b[32m204\x1b[0m") ||
		strings.Contains(colored.String(), "q=1") {
		t.Errorf("custom log %q, color log %q", &custom, &colored)
	}
}

func TestForwardedSchemeUsesOnlyTrustedPeers(t *testing.T) {
	for _, tc := range []struct {
		peer, header, want string
		trust, secure      bool
	}{
		{"192.0.2.1:42", "https", "http", true, false},
		{"10.0.0.1:42", "https", "http", false, false},
		{"10.0.0.1:42", "http, HTTPS", "https", true, false},
		{"10.0.0.1:42", "https, invalid", "http", true, false},
		{"192.0.2.1:42", "http", "https", true, true},
		{"10.0.0.1:42", "http", "http", true, true},
	} {
		app := opengo.New()
		app.Use(middleware.ClientIPWithConfig(middleware.ClientIPConfig{
			TrustedProxies: []string{"10.0.0.0/8"}, TrustForwardedScheme: tc.trust,
		}))
		app.GET("/", func(c *opengo.Context) error { return c.String(200, c.Scheme()) })
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-Forwarded-Proto", tc.header)
		if tc.secure {
			req.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Errorf("%+v: %d %q", tc, rec.Code, rec.Body)
		}
	}
}

func TestRecordedErrorLoggingAndDefaultMiddleware(t *testing.T) {
	var report, access bytes.Buffer
	app := middleware.Default(opengo.Config{Logger: slog.New(slog.NewTextHandler(&access, nil))})
	app.Use(middleware.ErrorLogger(middleware.ErrorLoggerConfig{
		Logger: slog.New(slog.NewTextHandler(&report, nil)),
		Types:  opengo.ErrorTypeBind,
	}))
	app.GET("/", func(c *opengo.Context) error {
		c.RecordError(errors.New("mismatch"), opengo.ErrorTypeBind, "form payload")
		c.RecordError(errors.New("excluded"), opengo.ErrorTypePrivate, nil)
		return opengo.Forbidden("blocked")
	})
	app.GET("/panic", func(*opengo.Context) error { panic("recover me") })
	for _, tc := range []struct {
		path   string
		status int
	}{{"/?secret=no-log", 403}, {"/panic", 500}} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %q", tc.path, rec.Code, rec.Body)
		}
	}
	if got := report.String(); !strings.Contains(got, "mismatch") ||
		!strings.Contains(got, "form payload") || strings.Contains(got, "excluded") {
		t.Errorf("recorded error log = %q", got)
	}
	if got := access.String(); !strings.Contains(got, "status=403") ||
		!strings.Contains(got, "panic recovered") || strings.Contains(got, "secret=no-log") {
		t.Errorf("default middleware logs = %q", got)
	}
}

func TestConsoleLoggerCanSkipPathsAndIncludeQuery(t *testing.T) {
	var output bytes.Buffer
	app := opengo.New()
	app.Use(middleware.Logger(middleware.LoggerConfig{
		Logger:    slog.New(slog.NewTextHandler(&output, nil)),
		SkipPaths: []string{"/skip"}, IncludeQuery: true,
	}))
	reply := func(c *opengo.Context) error { return c.NoContent(204) }
	app.GET("/skip", reply)
	app.GET("/show", reply)
	for _, path := range []string{"/skip?q=hidden", "/show?q=visible"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 204 {
			t.Errorf("%s returned %d", path, w.Code)
		}
	}
	if got := output.String(); strings.Contains(got, "hidden") || !strings.Contains(got, "query=\"q=visible\"") {
		t.Errorf("configured access log = %q", got)
	}
}
