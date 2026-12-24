package opengo_test

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ulims/opengo"
)

type item struct {
	XMLName xml.Name `xml:"item" json:"-"`
	ID      string   `xml:"id" json:"id" uri:"id"`
	Name    string   `xml:"name" json:"name" validate:"required"`
}

// fakeYAML is a stand-in codec ("name: value" lines) so tests stay stdlib-only.
type fakeYAML struct{}

func (fakeYAML) Marshal(v any) ([]byte, error) {
	it := v.(item)
	return []byte("id: " + it.ID + "\nname: " + it.Name + "\n"), nil
}

func (fakeYAML) Unmarshal(b []byte, v any) error {
	it := v.(*item)
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		k, val, ok := strings.Cut(line, ": ")
		if !ok {
			return fmt.Errorf("bad line %q", line)
		}
		switch k {
		case "id":
			it.ID = val
		case "name":
			it.Name = val
		}
	}
	return nil
}

func send(app http.Handler, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func TestRenderXMLYAMLHTML(t *testing.T) {
	app := opengo.New(opengo.Config{YAML: fakeYAML{}})
	app.LoadHTMLFS(fstest.MapFS{"page.html": {Data: []byte(`{{define "page"}}<p>{{.}}</p>{{end}}`)}}, "*.html")
	it := item{ID: "1", Name: "Rice & <Beans>"}
	app.GET("/xml", func(c *opengo.Context) error { return c.XML(200, it) })
	app.GET("/yaml", func(c *opengo.Context) error { return c.YAML(201, it) })
	app.GET("/html", func(c *opengo.Context) error { return c.HTML(200, "page", "<script>x</script>") })
	app.GET("/badtpl", func(c *opengo.Context) error { return c.HTML(200, "missing", nil) })

	rec := send(app, "GET", "/xml", "")
	if rec.Header().Get("Content-Type") != "application/xml; charset=utf-8" ||
		rec.Body.String() != "<item><id>1</id><name>Rice &amp; &lt;Beans&gt;</name></item>" {
		t.Fatalf("xml: %q %q", rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if rec := send(app, "GET", "/yaml", ""); rec.Code != 201 || rec.Body.String() != "id: 1\nname: Rice & <Beans>\n" {
		t.Fatalf("yaml: %d %q", rec.Code, rec.Body.String())
	}
	rec = send(app, "GET", "/html", "")
	if rec.Header().Get("Content-Type") != "text/html; charset=utf-8" || rec.Body.String() != "<p>&lt;script&gt;x&lt;/script&gt;</p>" {
		t.Fatalf("html must be escaped: %q", rec.Body.String())
	}
	if rec := send(app, "GET", "/badtpl", ""); rec.Code != 500 || strings.Contains(rec.Body.String(), "<p>") {
		t.Fatalf("template error must be a clean 500, got %d %q", rec.Code, rec.Body.String())
	}

	noYAML := opengo.New()
	noYAML.GET("/yaml", func(c *opengo.Context) error { return c.YAML(200, it) })
	if rec := send(noYAML, "GET", "/yaml", ""); rec.Code != 500 {
		t.Fatalf("YAML without codec = %d, want 500", rec.Code)
	}
}

func TestNegotiate(t *testing.T) {
	app := opengo.New(opengo.Config{YAML: fakeYAML{}})
	app.LoadHTMLFS(fstest.MapFS{"p.html": {Data: []byte(`{{define "p"}}<b>{{.Name}}</b>{{end}}`)}}, "*.html")
	it := item{ID: "1", Name: "Rice"}
	app.GET("/neg", func(c *opengo.Context) error {
		return c.Negotiate(200, opengo.Negotiation{Data: it, HTMLName: "p"})
	})
	for _, tc := range []struct{ accept, wantCT string }{
		{"", "application/json"},                                 // no Accept: first offer
		{"*/*", "application/json"},                              // wildcard: first offer
		{"application/xml", "application/xml"},                   // exact
		{"text/xml, application/json;q=0.5", "application/json"}, // text/xml not offered by default
		{"application/json;q=0.5, application/xml;q=0.9", "application/xml"},
		{"application/json;q=0, */*", "application/xml"},              // q=0 excludes JSON
		{"application/*;q=0.2, application/yaml", "application/yaml"}, // specific beats type wildcard
		{"text/html,application/xhtml+xml,*/*;q=0.8", "text/html"},    // browser
		{"image/png", "application/json"},                             // 406 is an envelope (JSON)
	} {
		rec := send(app, "GET", "/neg", "", "Accept", tc.accept)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.wantCT) {
			t.Errorf("Accept %q: Content-Type %q, want %s", tc.accept, ct, tc.wantCT)
		}
		if rec.Header().Get("Vary") != "Accept" {
			t.Errorf("Accept %q: missing Vary: Accept", tc.accept)
		}
	}
	if rec := send(app, "GET", "/neg", "", "Accept", "image/png"); rec.Code != http.StatusNotAcceptable ||
		!strings.Contains(rec.Body.String(), opengo.CodeNotAcceptable) {
		t.Fatalf("unacceptable: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBindXMLYAMLURI(t *testing.T) {
	app := opengo.New(opengo.Config{YAML: fakeYAML{}})
	app.PUT("/items/{id}", func(c *opengo.Context) error {
		var it item
		if err := c.Bind(&it); err != nil {
			return err
		}
		return c.JSON(200, it)
	})
	app.GET("/uri/{id}", func(c *opengo.Context) error {
		var p struct {
			ID string `uri:"id" validate:"required"`
		}
		if err := c.BindURI(&p); err != nil {
			return err
		}
		return c.String(200, p.ID)
	})
	for _, tc := range []struct{ ct, body, want string }{
		{"application/xml", "<item><id>ignored</id><name>Rice</name></item>", `{"id":"7","name":"Rice"}`},
		{"text/xml; charset=utf-8", "<item><name>Beans</name></item>", `{"id":"7","name":"Beans"}`},
		{"application/yaml", "name: Yam", `{"id":"7","name":"Yam"}`},
		{"application/json", `{"name":"Corn"}`, `{"id":"7","name":"Corn"}`},
	} {
		rec := send(app, "PUT", "/items/7", tc.body, "Content-Type", tc.ct)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != tc.want {
			t.Errorf("%s: %d %s (path param must win over body)", tc.ct, rec.Code, rec.Body.String())
		}
	}
	if rec := send(app, "PUT", "/items/7", "<item><name>", "Content-Type", "application/xml"); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), "Malformed XML") {
		t.Errorf("malformed xml: %d %s", rec.Code, rec.Body.String())
	}
	if rec := send(app, "PUT", "/items/7", "<item><name></name></item>", "Content-Type", "application/xml"); rec.Code != 400 {
		t.Errorf("validation after XML bind: %d", rec.Code)
	}
	if rec := send(app, "GET", "/uri/abc", ""); rec.Body.String() != "abc" {
		t.Errorf("BindURI: %q", rec.Body.String())
	}
}

func TestSetBodyLimitRaisesAppLimit(t *testing.T) {
	app := opengo.New(opengo.Config{BodyLimit: 16})
	handler := func(c *opengo.Context) error {
		var v map[string]string
		if err := c.Bind(&v); err != nil {
			return err
		}
		return c.String(200, v["k"])
	}
	app.POST("/small", handler)
	app.POST("/big", func(c *opengo.Context) error { c.SetBodyLimit(1 << 20); return handler(c) })
	body := `{"k":"` + strings.Repeat("a", 100) + `"}`
	if rec := send(app, "POST", "/small", body, "Content-Type", "application/json"); rec.Code != 413 {
		t.Fatalf("app limit: %d", rec.Code)
	}
	if rec := send(app, "POST", "/big", body, "Content-Type", "application/json"); rec.Code != 200 {
		t.Fatalf("raised limit: %d %s", rec.Code, rec.Body.String())
	}
}

// The 404 path renders from a pre-encoded head and a cached timestamp; the
// result must still be a valid envelope with a real millisecond timestamp.
func TestNotFoundEnvelopeAndCachedHeads(t *testing.T) {
	app := opengo.New()
	app.GET("/renamed", func(c *opengo.Context) error { return opengo.ErrRouteNotFound.WithMessage(`Gone "away"`) })
	app.GET("/fields", func(c *opengo.Context) error {
		return opengo.ErrBodyRequired.WithFields(opengo.FieldError{Field: "name", Message: "required"})
	})
	var env struct {
		Success    bool   `json:"success"`
		StatusCode int    `json:"statusCode"`
		ErrorCode  string `json:"errorCode"`
		Message    string `json:"message"`
		Error      string `json:"error"`
		Errors     []struct{ Field string }
		Path       string `json:"path"`
		Timestamp  string `json:"timestamp"`
	}
	for range 3 { // same pooled context, same millisecond: cached timestamp path
		rec := send(app, "GET", "/nope/<x>", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("404 body is not JSON: %v\n%s", err, rec.Body.String())
		}
		ts, err := time.Parse("2006-01-02T15:04:05.000Z", env.Timestamp)
		if err != nil || time.Since(ts) > time.Minute || time.Since(ts) < -time.Minute {
			t.Fatalf("timestamp %q: %v", env.Timestamp, err)
		}
		if rec.Code != 404 || env.Success || env.ErrorCode != opengo.CodeRouteNotFound ||
			env.Message != opengo.ErrRouteNotFound.Message || env.Error != env.Message || env.Path != "/nope/<x>" {
			t.Fatalf("404 envelope: %s", rec.Body.String())
		}
	}
	// A copy with another message must not reuse the cached head.
	rec := send(app, "GET", "/renamed", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Message != `Gone "away"` || env.Error != `Gone "away"` {
		t.Fatalf("WithMessage copy: %s", rec.Body.String())
	}
	// Field errors still render.
	rec = send(app, "GET", "/fields", "")
	env.Errors = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if len(env.Errors) != 1 || env.Errors[0].Field != "name" {
		t.Fatalf("WithFields copy: %s", rec.Body.String())
	}
}
