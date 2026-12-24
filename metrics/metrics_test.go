package metrics_test

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/metrics"
)

func TestCollector(t *testing.T) {
	m := metrics.New(metrics.Config{Namespace: "shop", ConstLabels: map[string]string{"service": `st"ore`},
		Skip: func(c *opengo.Context) bool { return c.Path() == "/metrics" }})
	app := opengo.New()
	app.Use(m.Middleware())
	app.GET("/items/{id}", func(c *opengo.Context) error { return c.String(200, "item") })
	app.POST("/items", func(c *opengo.Context) error { return opengo.Conflict("dup") })
	app.GET("/metrics", m.Endpoint())

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := "/items/" + string(rune('a'+i%26))
			app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
		}()
	}
	wg.Wait()
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/items", nil))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/missing/1", nil))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("BREW", "/items/a", nil))

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	out := rec.Body.String()
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("content type %q", rec.Header().Get("Content-Type"))
	}
	const l = `service="st\"ore",`
	for _, want := range []string{
		"# TYPE shop_http_requests_total counter",
		`shop_http_requests_total{` + l + `method="GET",route="/items/{id}",status="200"} 50`,
		`shop_http_requests_total{` + l + `method="POST",route="/items",status="409"} 1`,
		`shop_http_requests_total{` + l + `method="GET",route="unmatched",status="404"} 1`,
		`shop_http_requests_total{` + l + `method="OTHER",route="unmatched",status="405"} 1`,
		`shop_http_request_duration_seconds_bucket{` + l + `method="GET",route="/items/{id}",status="200",le="+Inf"} 50`,
		`shop_http_request_duration_seconds_count{` + l + `method="GET",route="/items/{id}",status="200"} 50`,
		`shop_http_response_size_bytes_total{` + l + `method="GET",route="/items/{id}",status="200"} 200`,
		`shop_http_requests_in_flight{service="st\"ore"} 0`,
		"# TYPE go_goroutines gauge",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(out, `route="/metrics"`) || strings.Contains(out, "/items/a") {
		t.Error("skipped route or raw path leaked into labels")
	}
	// Buckets are cumulative.
	var last string
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, `shop_http_request_duration_seconds_bucket{`+l+`method="GET",route="/items/{id}"`) {
			last = line
		}
	}
	if !strings.HasSuffix(last, " 50") {
		t.Errorf("last bucket %q", last)
	}
}

func TestObserveAllocs(t *testing.T) {
	m := metrics.New(metrics.Config{NoRuntime: true})
	app := opengo.New()
	app.Use(m.Middleware())
	app.GET("/a/{id}", func(c *opengo.Context) error { return c.NoContent(204) })
	req := httptest.NewRequest("GET", "/a/1", nil)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req) // create the series
	if n := testing.AllocsPerRun(200, func() { app.ServeHTTP(w, req) }); n != 0 {
		t.Fatalf("recording allocates %v per request", n)
	}
}

func BenchmarkMiddleware(b *testing.B) {
	for _, on := range []bool{false, true} {
		app := opengo.New()
		if on {
			app.Use(metrics.New(metrics.Config{NoRuntime: true}).Middleware())
		}
		app.GET("/a/{id}", func(c *opengo.Context) error { return c.NoContent(204) })
		req := httptest.NewRequest("GET", "/a/1", nil)
		w := httptest.NewRecorder()
		name := "off"
		if on {
			name = "on"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				app.ServeHTTP(w, req)
			}
		})
	}
}
