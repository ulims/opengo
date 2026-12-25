package benchmarks

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-chi/chi/v5"
	"github.com/gofiber/fiber/v3"
	"github.com/labstack/echo/v4"
	"github.com/ulims/opengo"
)

// Exercise native servers over the same keep-alive client. An HTTP adapter
// would charge Fiber for converting requests between two HTTP engines.
func comparisonServer(t testing.TB, name string) string {
	t.Helper()
	const pattern = "/items/{id}"
	var h http.Handler
	switch name {
	case "OpenGo":
		a := opengo.New(opengo.Config{})
		a.GET(pattern, func(c *opengo.Context) error { return c.String(200, c.Param("id")) })
		h = a
	case "Gin":
		a := gin.New()
		a.GET("/items/:id", func(c *gin.Context) { c.String(200, "%s", c.Param("id")) })
		h = a
	case "Chi":
		a := chi.NewRouter()
		a.Get(pattern, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, chi.URLParam(r, "id")) })
		h = a
	case "Echo":
		a := echo.New()
		a.GET("/items/:id", func(c echo.Context) error { return c.String(200, c.Param("id")) })
		h = a
	case "Fiber":
		a := fiber.New()
		a.Get("/items/:id", func(c fiber.Ctx) error { return c.SendString(c.Params("id")) })
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- a.Listener(l, fiber.ListenConfig{DisableStartupMessage: true}) }()
		t.Cleanup(func() {
			if err := a.ShutdownWithTimeout(5 * time.Second); err != nil {
				t.Error(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(6 * time.Second):
				t.Error("listener shutdown timed out")
			}
		})
		return "http://" + l.Addr().String()
	default:
		t.Fatal(name)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

var comparisonNames = []string{"OpenGo", "Gin", "Echo", "Fiber", "Chi"}

func comparisonRequest(t testing.TB, name string) func() {
	base := comparisonServer(t, name)
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	check := func(id string) {
		res, err := client.Get(base + "/items/" + id)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || string(body) != id {
			t.Fatal(fmt.Errorf("GET %s: status %d body %q error %v", id, res.StatusCode, body, err))
		}
	}
	check("warmup")
	return func() { check("catalog") }
}

func TestNativeHTTPParity(t *testing.T) {
	for _, name := range comparisonNames {
		t.Run(name, func(t *testing.T) { comparisonRequest(t, name)() })
	}
}

func BenchmarkNativeHTTP(b *testing.B) {
	for _, name := range comparisonNames {
		b.Run(name, func(b *testing.B) {
			request := comparisonRequest(b, name)
			b.ReportAllocs()
			for b.Loop() {
				request()
			}
		})
	}
}
