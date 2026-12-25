package benchmarks

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
	"github.com/ulims/opengo"
)

type httpPayload struct {
	Name  string `json:"name" binding:"required" validate:"required"`
	Notes string `json:"notes"`
	Items []int  `json:"items"`
}

func httpRouters() (*gin.Engine, *opengo.App) {
	return httpRoutersWithConfig(opengo.Config{})
}

func httpRoutersWithConfig(cfg opengo.Config) (*gin.Engine, *opengo.App) {
	g := gin.New()
	o := opengo.New(cfg)
	for range 4 {
		g.Use(func(c *gin.Context) { c.Next() })
		o.Use(func(next opengo.HandlerFunc) opengo.HandlerFunc {
			return func(c *opengo.Context) error { return next(c) }
		})
	}
	g.GET("/ping", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	o.GET("/ping", func(c *opengo.Context) error { return c.NoContent(http.StatusNoContent) })
	g.GET("/orgs/:org/projects/:project", func(c *gin.Context) {
		c.Render(http.StatusOK, render.String{Format: c.Param("project")})
	})
	o.GET("/orgs/{org}/projects/{project}", func(c *opengo.Context) error {
		return c.String(http.StatusOK, c.Param("project"))
	})
	g.POST("/echo", func(c *gin.Context) {
		var input httpPayload
		if err := c.ShouldBindJSON(&input); err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		c.JSON(http.StatusOK, &input)
	})
	o.POST("/echo", func(c *opengo.Context) error {
		var input httpPayload
		if err := c.BindBody(&input); err != nil {
			return err
		}
		return c.JSON(http.StatusOK, &input)
	})
	return g, o
}

type httpWorkload struct {
	name, method, path, body, want string
	status                         int
	defaultResponse                bool
}

func httpWorkloads() []httpWorkload {
	workloads := []httpWorkload{
		{name: "Static", method: http.MethodGet, path: "/ping", status: http.StatusNoContent},
		{name: "Parameters", method: http.MethodGet, path: "/orgs/demo/projects/catalog", status: http.StatusOK, want: "catalog"},
		{name: "Missing", method: http.MethodGet, path: "/orgs/demo/projects/catalog/activity", status: http.StatusNotFound},
	}
	for _, size := range []int{1024, 16 << 10} {
		body := fmt.Sprintf(`{"name":"catalog","notes":"%s","items":[1,2,3,4,5,6]}`, strings.Repeat("a", size))
		workloads = append(workloads, httpWorkload{
			name: fmt.Sprintf("JSON%dKiB", size>>10), method: http.MethodPost, path: "/echo",
			status: http.StatusOK, body: body, want: body,
		})
	}
	return workloads
}

func BenchmarkHTTPConcurrent(b *testing.B) {
	gin.EnableJsonDecoderDisallowUnknownFields()
	for _, workload := range httpWorkloads() {
		for _, router := range []string{"Gin", "Opengo"} {
			b.Run(workload.name+"/"+router, func(b *testing.B) {
				g, o := httpRouters()
				g.NoRoute(func(c *gin.Context) {
					c.Status(http.StatusNotFound)
					c.Writer.WriteHeaderNow()
				})
				o.NoRoute(func(c *opengo.Context) error { return c.NoContent(http.StatusNotFound) })
				var handler http.Handler = g
				if router == "Opengo" {
					handler = o
				}
				benchmarkHTTP(b, handler, workload)
			})
		}
	}
}

// Keep default 404 responses separate because the response bodies differ.
func BenchmarkHTTPDefault404(b *testing.B) {
	g, o := httpRouters()
	workload := httpWorkload{
		method: http.MethodGet, path: "/orgs/demo/projects/catalog/activity",
		status: http.StatusNotFound, defaultResponse: true,
	}
	b.Run("Gin", func(b *testing.B) { benchmarkHTTP(b, g, workload) })
	b.Run("Opengo", func(b *testing.B) { benchmarkHTTP(b, o, workload) })
}

func benchmarkHTTP(b *testing.B, handler http.Handler, workload httpWorkload) {
	const clients = 32
	const latencyStride = 16
	server := httptest.NewServer(handler)
	defer server.Close()
	transport := &http.Transport{
		MaxIdleConns: clients, MaxIdleConnsPerHost: clients, MaxConnsPerHost: clients,
		DisableCompression: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	target := server.URL + workload.path
	send := func() (*http.Response, error) {
		req, err := http.NewRequest(workload.method, target, strings.NewReader(workload.body))
		if err != nil {
			return nil, err
		}
		if workload.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		return client.Do(req)
	}
	resp, err := send()
	if err != nil {
		b.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != workload.status {
		b.Fatalf("warmup status %d, want %d, read error %v", resp.StatusCode, workload.status, err)
	}
	if !workload.defaultResponse && strings.TrimSuffix(string(body), "\n") != workload.want {
		b.Fatalf("warmup response differs from the expected %d bytes", len(workload.want))
	}

	var latencies [clients][]time.Duration
	for i := range latencies {
		latencies[i] = make([]time.Duration, 0, b.N/clients/latencyStride+1)
	}
	var workers sync.WaitGroup
	b.ReportAllocs()
	b.ResetTimer()
	for worker := range clients {
		workers.Go(func() {
			samples := latencies[worker]
			for i := worker; i < b.N; i += clients {
				sample := (i/clients)%latencyStride == 0
				var start time.Time
				if sample {
					start = time.Now()
				}
				resp, err := send()
				if err != nil {
					b.Error(err)
					return
				}
				_, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != workload.status {
					b.Errorf("status %d, want %d, read error %v", resp.StatusCode, workload.status, err)
					return
				}
				if sample {
					samples = append(samples, time.Since(start))
				}
			}
			latencies[worker] = samples
		})
	}
	workers.Wait()
	b.StopTimer()
	if b.Failed() {
		return
	}

	samples := slices.Concat(latencies[:]...)
	slices.Sort(samples)
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
	b.ReportMetric(float64(samples[(len(samples)-1)*50/100].Nanoseconds())/1000, "p50-us")
	b.ReportMetric(float64(samples[(len(samples)-1)*99/100].Nanoseconds())/1000, "p99-us")
}
