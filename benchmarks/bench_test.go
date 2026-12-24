// Package benchmarks compares opengo with gin and chi on identical workloads.
// It is a separate module so opengo itself stays dependency-free.
//
//	cd benchmarks && go test -bench . -benchmem
package benchmarks

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/go-chi/chi/v5"

	"github.com/ulims/opengo"
)

type route struct {
	method string
	path   string
}

// nopWriter discards output, like gin's mockWriter, so we measure routers not recorders.
type nopWriter struct{ h http.Header }

func (w *nopWriter) Header() http.Header         { return w.h }
func (w *nopWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *nopWriter) WriteHeader(int)             {}

func newWriter() *nopWriter { return &nopWriter{h: http.Header{}} }

var colonParam = regexp.MustCompile(`:([A-Za-z_][A-Za-z0-9_]*)`)

func braces(p string) string { return colonParam.ReplaceAllString(p, "{$1}") }

// concrete request path: ":name" -> "name"
func concrete(p string) string { return colonParam.ReplaceAllString(p, "$1") }

func init() { gin.SetMode(gin.ReleaseMode) }

// ---------------------------------------------------------------- routers

func ginRouter(routes []route, h gin.HandlerFunc) http.Handler {
	r := gin.New()
	for _, rt := range routes {
		r.Handle(rt.method, rt.path, h)
	}
	return r
}

func opengoRouter(routes []route, h opengo.HandlerFunc) http.Handler {
	r := opengo.New()
	for _, rt := range routes {
		r.Add(rt.method, braces(rt.path), h)
	}
	return r
}

func chiRouter(routes []route, h http.HandlerFunc) http.Handler {
	r := chi.NewRouter()
	for _, rt := range routes {
		r.MethodFunc(rt.method, braces(rt.path), h)
	}
	return r
}

func run(b *testing.B, h http.Handler, method, path string) {
	req := httptest.NewRequest(method, path, nil)
	w := newWriter()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		h.ServeHTTP(w, req)
	}
}

func runAll(b *testing.B, h http.Handler, routes []route) {
	reqs := make([]*http.Request, len(routes))
	for i, rt := range routes {
		reqs[i] = httptest.NewRequest(rt.method, concrete(rt.path), nil)
	}
	w := newWriter()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, r := range reqs {
			h.ServeHTTP(w, r)
		}
	}
}

// ---------------------------------------------------------------- static

var ping = []route{{"GET", "/ping"}}

func BenchmarkStatic_Gin(b *testing.B) {
	run(b, ginRouter(ping, func(*gin.Context) {}), "GET", "/ping")
}
func BenchmarkStatic_Opengo(b *testing.B) {
	run(b, opengoRouter(ping, func(*opengo.Context) error { return nil }), "GET", "/ping")
}
func BenchmarkStatic_Chi(b *testing.B) {
	run(b, chiRouter(ping, func(http.ResponseWriter, *http.Request) {}), "GET", "/ping")
}

// ---------------------------------------------------------------- 5 params

var fiveParams = []route{{"GET", "/param/:p1/:p2/:p3/:p4/:p5"}}

const fivePath = "/param/path/to/parameter/john/12345"

func BenchmarkParam5_Gin(b *testing.B) {
	run(b, ginRouter(fiveParams, func(c *gin.Context) { _ = c.Param("p5") }), "GET", fivePath)
}
func BenchmarkParam5_Opengo(b *testing.B) {
	run(b, opengoRouter(fiveParams, func(c *opengo.Context) error { _ = c.Param("p5"); return nil }), "GET", fivePath)
}
func BenchmarkParam5_Chi(b *testing.B) {
	run(b, chiRouter(fiveParams, func(_ http.ResponseWriter, r *http.Request) { _ = chi.URLParam(r, "p5") }), "GET", fivePath)
}

// ---------------------------------------------------------------- GitHub API (all 203 routes per op)

func BenchmarkGithubAll_Gin(b *testing.B) {
	runAll(b, ginRouter(githubAPI, func(*gin.Context) {}), githubAPI)
}
func BenchmarkGithubAll_Opengo(b *testing.B) {
	runAll(b, opengoRouter(githubAPI, func(*opengo.Context) error { return nil }), githubAPI)
}
func BenchmarkGithubAll_Chi(b *testing.B) {
	runAll(b, chiRouter(githubAPI, func(http.ResponseWriter, *http.Request) {}), githubAPI)
}

// ---------------------------------------------------------------- JSON response

type status struct {
	Status string `json:"status"`
}

var jsonRoute = []route{{"GET", "/json"}}

func BenchmarkJSON_Gin(b *testing.B) {
	run(b, ginRouter(jsonRoute, func(c *gin.Context) { c.JSON(200, status{"ok"}) }), "GET", "/json")
}
func BenchmarkJSON_Opengo(b *testing.B) {
	run(b, opengoRouter(jsonRoute, func(c *opengo.Context) error { return c.JSON(200, status{"ok"}) }), "GET", "/json")
}

// Opengo's full enterprise envelope (requestId, timestamp, path, …) for reference.
func BenchmarkJSONEnvelope_Opengo(b *testing.B) {
	run(b, opengoRouter(jsonRoute, func(c *opengo.Context) error { return c.OK(status{"ok"}) }), "GET", "/json")
}

// ---------------------------------------------------------------- middleware chain

func BenchmarkMiddleware4_Gin(b *testing.B) {
	r := gin.New()
	for range 4 {
		r.Use(func(c *gin.Context) { c.Next() })
	}
	r.GET("/ping", func(*gin.Context) {})
	run(b, r, "GET", "/ping")
}
func BenchmarkMiddleware4_Opengo(b *testing.B) {
	r := opengo.New()
	for range 4 {
		r.Use(func(next opengo.HandlerFunc) opengo.HandlerFunc {
			return func(c *opengo.Context) error { return next(c) }
		})
	}
	r.GET("/ping", func(*opengo.Context) error { return nil })
	run(b, r, "GET", "/ping")
}

// ---------------------------------------------------------------- 404

func Benchmark404_Gin(b *testing.B) {
	run(b, ginRouter(githubAPI, func(*gin.Context) {}), "GET", "/nothing/here")
}
func Benchmark404_Opengo(b *testing.B) {
	run(b, opengoRouter(githubAPI, func(*opengo.Context) error { return nil }), "GET", "/nothing/here")
}

// ---------------------------------------------------------------- correctness guard

func TestAllRoutersServeGithubAPI(t *testing.T) {
	hs := map[string]http.Handler{
		"gin":    ginRouter(githubAPI, func(c *gin.Context) { c.Status(204) }),
		"opengo": opengoRouter(githubAPI, func(c *opengo.Context) error { return c.NoContent(204) }),
		"chi":    chiRouter(githubAPI, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }),
	}
	for name, h := range hs {
		for _, rt := range githubAPI {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(rt.method, concrete(rt.path), nil))
			if w.Code != 204 {
				t.Errorf("%s: %s %s -> %d", name, rt.method, rt.path, w.Code)
			}
		}
	}
}

// ---------------------------------------------------------------- parallel (pool + state under contention)

// Both routers only read these requests. Reuse the fixture across benchmark
// calibration runs to keep setup allocations out of later samples.
var parallelGithubRequests = sync.OnceValue(func() []*http.Request {
	reqs := make([]*http.Request, len(githubAPI))
	for i, rt := range githubAPI {
		reqs[i] = httptest.NewRequest(rt.method, concrete(rt.path), nil)
	}
	return reqs
})

func runParallel(b *testing.B, h http.Handler) {
	reqs := parallelGithubRequests()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		w := newWriter()
		i := 0
		for pb.Next() {
			h.ServeHTTP(w, reqs[i%len(reqs)])
			i++
		}
	})
}

func BenchmarkParallelGithub_Gin(b *testing.B) {
	runParallel(b, ginRouter(githubAPI, func(c *gin.Context) { _ = c.Param("owner") }))
}
func BenchmarkParallelGithub_Opengo(b *testing.B) {
	runParallel(b, opengoRouter(githubAPI, func(c *opengo.Context) error { _ = c.Param("owner"); return nil }))
}
