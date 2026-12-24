package pprof_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/pprof"
)

func TestRegister(t *testing.T) {
	app := opengo.New()
	guard := func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if c.Header("X-Admin") != "yes" {
				return opengo.Forbidden("admins only")
			}
			return next(c)
		}
	}
	pprof.Register(app.Group("/internal"), "", guard)
	get := func(path string, admin bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		if admin {
			req.Header.Set("X-Admin", "yes")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("/internal/debug/pprof/", false); rec.Code != 403 {
		t.Fatalf("middleware must guard pprof: %d", rec.Code)
	}
	if rec := get("/internal/debug/pprof/", true); rec.Code != 200 || !strings.Contains(rec.Body.String(), "goroutine") {
		t.Fatalf("index: %d", rec.Code)
	}
	if rec := get("/internal/debug/pprof", true); rec.Code != 301 || rec.Header().Get("Location") != "/internal/debug/pprof/" {
		t.Fatalf("bare prefix: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get("/internal/debug/pprof/goroutine?debug=1", true); rec.Code != 200 || !strings.Contains(rec.Body.String(), "goroutine profile") {
		t.Fatalf("goroutine: %d %.80s", rec.Code, rec.Body.String())
	}
	if rec := get("/internal/debug/pprof/cmdline", true); rec.Code != 200 {
		t.Fatalf("cmdline: %d", rec.Code)
	}
}
