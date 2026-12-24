package middleware_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func FuzzForwardingPeer(f *testing.F) {
	f.Add("sample, with; separators", true)
	f.Add(`quotes " and \`, false)
	app := opengo.New()
	app.Use(middleware.ClientIPWithConfig(middleware.ClientIPConfig{
		TrustedProxies: []string{"192.0.2.1"}, Headers: []string{"Forwarded"},
	}))
	app.GET("/", func(c *opengo.Context) error { return c.String(http.StatusOK, c.RealIP()) })
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	f.Fuzz(func(t *testing.T, note string, trusted bool) {
		if len(note) > 1024 {
			return
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "192.0.2.2:1234"
		want := "192.0.2.2"
		if trusted {
			r.RemoteAddr = "192.0.2.1:1234"
			want = "203.0.113.7"
		}
		r.Header.Add("Forwarded", `for=203.0.113.7;note="`+quote.Replace(note)+`"`)
		w := serveReq(app, r)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("status %d, client IP %q, want %q", w.Code, w.Body.String(), want)
		}
	})
}

func TestForwardingTrustBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, peer, want string
		proxy            string
		headers          http.Header
	}{
		{"direct ignores platform", "192.0.2.10:80", "192.0.2.10", "10.0.0.1", http.Header{"X-Edge-Ip": {"203.0.113.5"}, "X-Forwarded-For": {"203.0.113.6"}}},
		{"trusted platform", "[::ffff:10.0.0.1]:80", "203.0.113.5", "::ffff:10.0.0.1", http.Header{"X-Edge-Ip": {"203.0.113.5"}}},
		{"mapped proxy subnet and repeated line", "10.0.0.1:80", "203.0.113.7", "::ffff:10.0.0.0/104", http.Header{"X-Forwarded-For": {"192.0.2.10", "203.0.113.7, 10.0.0.2"}}},
		{"forwarded quoted metadata", "10.0.0.1:80", "2001:db8::7", "10.0.0.0/8", http.Header{"Forwarded": {`for="[2001:db8::7]:80";note="one; two, three", for=10.0.0.2`}}},
		{"forwarded missing predecessor", "10.0.0.1:80", "10.0.0.2", "10.0.0.0/8", http.Header{"Forwarded": {"for=203.0.113.7, proto=https, for=10.0.0.2"}}},
		{"ambiguous predecessor", "10.0.0.1:80", "10.0.0.1", "10.0.0.0/8", http.Header{"Forwarded": {"for=203.0.113.7;for=203.0.113.8"}, "X-Real-Ip": {"203.0.113.9"}}},
		{"duplicate single address", "10.0.0.1:80", "10.0.0.1", "10.0.0.0/8", http.Header{"X-Real-Ip": {"203.0.113.7", "203.0.113.8"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := opengo.New()
			app.Use(middleware.ClientIPWithConfig(middleware.ClientIPConfig{
				TrustedProxies: []string{tc.proxy}, Headers: []string{"Forwarded", "X-Forwarded-For", "X-Real-IP"},
				PlatformHeader: "X-Edge-IP", RequireTrustedPlatformPeer: true,
			}))
			app.GET("/", func(c *opengo.Context) error { return c.String(200, c.RealIP()) })
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.peer
			r.Header = tc.headers
			if w := serveReq(app, r); w.Code != 200 || w.Body.String() != tc.want {
				t.Errorf("status %d, got %q, want %q", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestRequestLimitsHTTP1AndHTTP2(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("HTTP%d", version), func(t *testing.T) {
			app := opengo.New()
			app.Use(middleware.ClientIP("127.0.0.1"), middleware.BodyLimit(4))
			app.POST("/", opengo.WrapFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err == nil {
					_, _ = io.WriteString(w, opengo.ClientIPFrom(r.Context()))
				}
			}))
			server := httptest.NewUnstartedServer(app)
			server.EnableHTTP2 = version == 2
			server.StartTLS()
			defer server.Close()
			for _, tc := range []struct {
				body     string
				streamed bool
				status   int
			}{{"four", true, 200}, {"extra", false, 413}, {"extra", true, 413}} {
				var body io.Reader = strings.NewReader(tc.body)
				if tc.streamed {
					body = io.NopCloser(body)
				}
				req, err := http.NewRequest(http.MethodPost, server.URL, body)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("X-Forwarded-For", "203.0.113.7")
				res, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != tc.status || res.ProtoMajor != version ||
					tc.status == 200 && string(data) != "203.0.113.7" || tc.status == 413 && !strings.Contains(string(data), opengo.CodePayloadTooLarge) {
					t.Fatalf("HTTP%d streamed=%t response %s %d %q, err %v", version, tc.streamed, res.Proto, res.StatusCode, data, err)
				}
			}
		})
	}
}

func TestRateLimitBoundedKeys(t *testing.T) {
	now := time.Unix(1000, 0)
	app := opengo.New()
	app.Use(middleware.RateLimit(middleware.RateLimitConfig{
		Limit: 2, MaxKeys: 8, Window: time.Second, Now: func() time.Time { return now },
		Key: func(c *opengo.Context) string { return c.Header("X-Client-ID") },
	}))
	app.GET("/", func(c *opengo.Context) error { return c.NoContent(http.StatusNoContent) })
	request := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Client-ID", key)
		return serveReq(app, r)
	}
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			w := request(fmt.Sprintf("client-%d", i))
			switch {
			case w.Code == 204:
				admitted.Add(1)
			case w.Code != 429 || w.Header().Get("Retry-After") == "":
				t.Errorf("unexpected saturation response: %d %v", w.Code, w.Header())
			}
		})
	}
	wg.Wait()
	if got := admitted.Load(); got != 8 {
		t.Errorf("admitted %d unique clients, want 8", got)
	}
	admitted.Store(0)
	for i := range 64 {
		if request(fmt.Sprintf("client-%d", i)).Code == 204 {
			admitted.Add(1)
		}
	}
	if got := admitted.Load(); got != 8 {
		t.Errorf("admitted %d existing clients, want 8", got)
	}
	now = now.Add(3 * time.Second)
	if w := request("new client"); w.Code != 204 {
		t.Errorf("state did not reclaim expired keys: %d", w.Code)
	}
}
