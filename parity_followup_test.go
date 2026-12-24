package opengo

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDynamicMapXML(t *testing.T) {
	value := H{"second": H{"message": "<hello>"}, "first": 3}
	data, err := xml.Marshal(value)
	want := "<map><first>3</first><second><message>&lt;hello&gt;</message></second></map>"
	if err != nil || string(data) != want {
		t.Fatalf("XML map = %q (%v), want %q", data, err, want)
	}
	if _, err := xml.Marshal(H{"tag><bad": "value"}); err == nil {
		t.Fatal("invalid element name accepted")
	}
}

type wrappedWriter struct{ http.ResponseWriter }

func (w wrappedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type testPusher struct {
	*httptest.ResponseRecorder
	pushed string
}

func (p *testPusher) Push(target string, _ *http.PushOptions) error {
	p.pushed = target
	return nil
}

func TestPusherAndParameterInjection(t *testing.T) {
	app := New()
	pusher := &testPusher{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest("GET", "/", nil)
	c := app.NewHandlerContext(wrappedWriter{pusher}, req)
	if p := c.Response().Pusher(); p == nil {
		t.Fatal("wrapped pusher was not found")
	} else if err := p.Push("/style.css", nil); err != nil || pusher.pushed != "/style.css" {
		t.Fatalf("push = %q (%v)", pusher.pushed, err)
	}
	req = c.bridgeRequest()
	c.AddParam("id", "first")
	c.AddParam("id", "last")
	if c.Param("id") != "last" || req.PathValue("id") != "last" {
		t.Fatalf("injected parameters = %v, %q", c.Params(), req.PathValue("id"))
	}
	if p := app.NewHandlerContext(httptest.NewRecorder(), req).Response().Pusher(); p != nil {
		t.Fatalf("unexpected pusher: %v", p)
	}
}

func TestAppModesAndDebugRoutes(t *testing.T) {
	t.Setenv("OPENGO_MODE", "debug")
	var logged []DebugRouteInfo
	record := func(info DebugRouteInfo) { logged = append(logged, info) }
	h := func(c *Context) error { return c.NoContent(204) }
	if ordinary := New(Config{DebugRoute: record}); ordinary.Mode() != ReleaseMode {
		t.Fatalf("default mode = %q", ordinary.Mode())
	} else {
		ordinary.GET("/", h)
	}
	app := New(Config{Mode: ModeFromEnv(), DebugRoute: record})
	app.GET("/status", h)
	if app.Mode() != DebugMode || !app.Config().ReloadHTML || len(logged) != 1 ||
		logged[0].Method != "GET" || logged[0].Pattern != "/status" ||
		!strings.Contains(logged[0].HandlerName, "TestAppModesAndDebugRoutes") {
		t.Fatalf("debug mode = %q, route messages = %+v", app.Mode(), logged)
	}
	if cfg := New(Config{Mode: TestMode}).Config(); cfg.Mode != TestMode || cfg.ReloadHTML {
		t.Fatalf("test mode = %q, reload = %v", cfg.Mode, cfg.ReloadHTML)
	}
}
