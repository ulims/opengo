package middleware_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func TestCustomRecoveryWithWriterUsesReturnedError(t *testing.T) {
	var diagnostics, appLogs bytes.Buffer
	app := opengo.New(opengo.Config{Logger: slog.New(slog.NewTextHandler(&appLogs, nil))})
	app.Use(middleware.CustomRecoveryWithWriter(&diagnostics, func(c *opengo.Context, recovered any) error {
		if c.Path() != "/panic" || recovered != "custom panic" {
			t.Errorf("recovery path=%q panic=%v", c.Path(), recovered)
		}
		return opengo.Conflict("Recovery handled the failure")
	}))
	app.GET("/panic", func(c *opengo.Context) error { panic("custom panic") })
	res := serve(app, httptest.NewRequest("GET", "/panic", nil))
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "Recovery handled the failure") || strings.Contains(res.Body.String(), "custom panic") {
		t.Fatalf("custom recovery response = %d %q", res.Code, res.Body.String())
	}
	if !strings.Contains(diagnostics.String(), "custom panic") || appLogs.Len() != 0 {
		t.Fatalf("recovery diagnostics=%q app logs=%q", &diagnostics, &appLogs)
	}
}

func TestCustomRecoveryResponseAndAbortHandler(t *testing.T) {
	calls := 0
	app := opengo.New()
	app.Use(middleware.CustomRecoveryWithWriter(nil, func(c *opengo.Context, _ any) error {
		calls++
		return c.String(http.StatusAccepted, "handled")
	}))
	app.GET("/handled", func(c *opengo.Context) error { panic("handled panic") })
	app.GET("/abort", func(c *opengo.Context) error { panic(fmt.Errorf("abort: %w", http.ErrAbortHandler)) })
	res := serve(app, httptest.NewRequest("GET", "/handled", nil))
	if res.Code != http.StatusAccepted || res.Body.String() != "handled" || calls != 1 {
		t.Fatalf("handled recovery = %d %q, calls=%d", res.Code, res.Body.String(), calls)
	}
	defer func() {
		err, ok := recover().(error)
		if !ok || !errors.Is(err, http.ErrAbortHandler) || calls != 1 {
			t.Errorf("abort panic=%v, recovery calls=%d", err, calls)
		}
	}()
	_ = serve(app, httptest.NewRequest("GET", "/abort", nil))
}
