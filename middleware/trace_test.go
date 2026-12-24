package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func TestParseTraceparent(t *testing.T) {
	good := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	sc, ok := middleware.ParseTraceparent(good)
	if !ok || sc.TraceIDString() != "4bf92f3577b34da6a3ce929d0e0e4736" || !sc.Sampled() || !sc.Remote {
		t.Fatalf("parse: %+v %v", sc, ok)
	}
	for _, bad := range []string{
		"",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7",       // short
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",    // zero trace
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",    // zero parent
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",    // uppercase
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",    // forbidden version
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-xx", // v00 must be exact
	} {
		if _, ok := middleware.ParseTraceparent(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, ok := middleware.ParseTraceparent("01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-future"); !ok {
		t.Error("future versions may append fields")
	}
}

func TestTrace(t *testing.T) {
	type result struct {
		sc       middleware.SpanContext
		identity opengo.Identity
		out      http.Header
	}
	var got result
	var ended struct {
		status  int
		pattern string
	}
	tracer := middleware.TracerFunc(func(c *opengo.Context, sc middleware.SpanContext) func(*opengo.Context, error) {
		return func(c *opengo.Context, err error) {
			ended.status, ended.pattern = c.Response().Status(), c.RoutePattern()
		}
	})
	app := opengo.New()
	app.Use(middleware.RequestID(), middleware.Trace(middleware.TraceConfig{Tracer: tracer}))
	app.GET("/orders/{id}", func(c *opengo.Context) error {
		got.sc, _ = middleware.SpanFrom(c.Context())
		got.identity = c.Identity()
		got.out = http.Header{}
		middleware.InjectTrace(c.Context(), got.out)
		if sc, ok := middleware.SpanOf(c); !ok || sc != got.sc {
			t.Error("SpanOf differs from SpanFrom")
		}
		return opengo.NotFoundMessage("no order")
	})
	call := func(hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/orders/7", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	// Continuing a caller's trace.
	rec := call(map[string]string{"Traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00", "Tracestate": "vendor=1"})
	if got.sc.TraceIDString() != "4bf92f3577b34da6a3ce929d0e0e4736" || got.sc.Sampled() ||
		got.sc.SpanIDString() == "00f067aa0ba902b7" || got.sc.Parent == [8]byte{} {
		t.Fatalf("continued span: %+v", got.sc)
	}
	if got.identity.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || rec.Header().Get("X-Trace-Id") != got.identity.TraceID ||
		!strings.Contains(rec.Body.String(), `"traceId":"4bf92f3577b34da6a3ce929d0e0e4736"`) {
		t.Fatalf("identity: %+v header=%q body=%s", got.identity, rec.Header().Get("X-Trace-Id"), rec.Body.String())
	}
	if tp := got.out.Get("Traceparent"); tp != "00-4bf92f3577b34da6a3ce929d0e0e4736-"+got.sc.SpanIDString()+"-00" || got.out.Get("Tracestate") != "vendor=1" {
		t.Fatalf("inject: %v", got.out)
	}
	if ended.status != 404 || ended.pattern != "/orders/{id}" {
		t.Fatalf("tracer end saw %+v", ended)
	}

	// A UUID X-Trace-Id is reused as the trace ID.
	call(map[string]string{"X-Trace-Id": "0f8fad5b-d9cb-469f-a165-70867728950e"})
	if got.sc.TraceIDString() != "0f8fad5bd9cb469fa16570867728950e" || got.sc.Remote || !got.sc.Sampled() {
		t.Fatalf("uuid reuse: %+v", got.sc)
	}

	// Nothing incoming: a fresh trace; Untrusted ignores the caller.
	call(nil)
	first := got.sc.TraceID
	call(nil)
	if !got.sc.IsValid() || got.sc.TraceID == first {
		t.Fatal("fresh traces must be random")
	}
	edge := opengo.New()
	edge.Use(middleware.Trace(middleware.TraceConfig{Untrusted: true}))
	edge.GET("/", func(c *opengo.Context) error { got.sc, _ = middleware.SpanOf(c); return nil })
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	edge.ServeHTTP(httptest.NewRecorder(), req)
	if got.sc.Remote || got.sc.TraceIDString() == "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatal("untrusted edge continued the caller's trace")
	}
	middleware.InjectTrace(context.Background(), http.Header{}) // no span: no-op
}

func BenchmarkTrace(b *testing.B) {
	app := opengo.New()
	app.Use(middleware.Trace())
	app.GET("/a", func(c *opengo.Context) error { return c.NoContent(204) })
	req := httptest.NewRequest("GET", "/a", nil)
	req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		app.ServeHTTP(w, req)
	}
}
