package opengo_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ulims/opengo"
)

func TestNamedRoutesAndURL(t *testing.T) {
	app := opengo.New()
	app.Group("/api/v1").GET("/orders/{id}/files/*", text("")).Name("orders.files")
	u, err := app.URL("orders.files", "id", "a b/c", "*", "x/y z.pdf")
	if err != nil || u != "/api/v1/orders/a%20b%2Fc/files/x/y%20z.pdf" {
		t.Fatalf("URL = %q, %v", u, err)
	}
	if _, err := app.URL("orders.files", "*", "x"); err == nil {
		t.Fatal("missing param must error")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate name must panic")
		}
	}()
	app.GET("/other", text("")).Name("orders.files")
}

func TestDeprecatedRouteHeaders(t *testing.T) {
	app := opengo.New()
	app.GET("/v1/old", text("ok")).Deprecated("Wed, 01 Jul 2027 00:00:00 GMT")
	w := do(t, app, "GET", "/v1/old", "")
	if w.Header().Get("Deprecation") != "true" || w.Header().Get("Sunset") == "" {
		t.Fatalf("headers %v", w.Header())
	}
}

func TestNoRouteNoMethodCustomMethodsAndMatch(t *testing.T) {
	app := opengo.New()
	app.NoRoute(func(c *opengo.Context) error { return c.String(404, "custom 404") })
	app.NoMethod(func(c *opengo.Context) error { return c.String(405, "custom 405 "+c.Response().Header().Get("Allow")) })
	app.Add("PROPFIND", "/dav", text("dav"))
	app.Match([]string{"PUT", "PATCH"}, "/item", text("updated"))

	if w := do(t, app, "GET", "/nope", ""); w.Body.String() != "custom 404" {
		t.Errorf("404: %q", w.Body.String())
	}
	if w := do(t, app, "DELETE", "/item", ""); w.Body.String() != "custom 405 OPTIONS, PATCH, PUT" {
		t.Errorf("405: %q", w.Body.String())
	}
	if w := do(t, app, "PROPFIND", "/dav", ""); w.Body.String() != "dav" {
		t.Errorf("custom method: %q", w.Body.String())
	}
	if w := do(t, app, "PATCH", "/item", ""); w.Body.String() != "updated" {
		t.Errorf("match: %q", w.Body.String())
	}
}

func TestRawAndCleanPath(t *testing.T) {
	raw := opengo.New(opengo.Config{UseRawPath: true})
	raw.GET("/files/{name}", func(c *opengo.Context) error { return c.String(200, c.Param("name")) })
	if w := do(t, raw, "GET", "/files/a%2Fb.txt", ""); w.Body.String() != "a/b.txt" {
		t.Errorf("raw path: %d %q", w.Code, w.Body.String())
	}
	clean := opengo.New(opengo.Config{CleanPath: true})
	clean.GET("/a/c", text("clean"))
	if w := do(t, clean, "GET", "//a/./b/../c", ""); w.Body.String() != "clean" {
		t.Errorf("clean path: %d %q", w.Code, w.Body.String())
	}
}

func TestStaticFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":      {Data: []byte("<h1>home</h1>")},
		"css/app.css":     {Data: []byte("body{}")},
		"private/key.txt": {Data: []byte("secret")},
		"docs/readme.md":  {Data: []byte("# docs")},
	}
	app := opengo.New()
	app.StaticFS("/assets", fsys)

	if w := do(t, app, "GET", "/assets/css/app.css", ""); w.Code != 200 || w.Body.String() != "body{}" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Errorf("file: %d %q %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
	}
	if w := do(t, app, "GET", "/assets", ""); w.Body.String() != "<h1>home</h1>" {
		t.Errorf("index: %d %q", w.Code, w.Body.String())
	}
	if w := do(t, app, "GET", "/assets/docs", ""); w.Code != 404 {
		t.Errorf("directory listing must be off: %d %q", w.Code, w.Body.String())
	}
	// Paths are cleaned and confined to the FS root: escaping it is impossible.
	for _, p := range []string{"/assets/../../etc/passwd", "/assets/%2e%2e/%2e%2e/etc/passwd", "/assets/missing.js"} {
		if w := do(t, app, "GET", p, ""); w.Code != 404 {
			t.Errorf("%s: %d %q", p, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("GET", "/assets/css/app.css", nil)
	r.Header.Set("Range", "bytes=0-3")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "body" {
		t.Errorf("range: %d %q", w.Code, w.Body.String())
	}
}

func TestAttachmentAndCookies(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "r.csv")
	_ = os.WriteFile(file, []byte("a,b"), 0o600)
	app := opengo.New()
	app.GET("/dl", func(c *opengo.Context) error { return c.Attachment(file, "rapport été.csv") })
	app.GET("/login", func(c *opengo.Context) error {
		c.SetCookie(&http.Cookie{Name: "sid", Value: "abc"})
		v, _ := c.Cookie("theme")
		return c.String(200, v)
	})
	w := do(t, app, "GET", "/dl", "")
	if w.Body.String() != "a,b" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment; filename*=utf-8''rapport%20%C3%A9t%C3%A9.csv") {
		t.Errorf("attachment: %q %q", w.Header().Get("Content-Disposition"), w.Body.String())
	}
	w = do(t, app, "GET", "/login", "", "Cookie", "theme=dark")
	sc := w.Header().Get("Set-Cookie")
	if w.Body.String() != "dark" || !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "SameSite=Lax") || !strings.Contains(sc, "Path=/") {
		t.Errorf("cookie: %q %q", sc, w.Body.String())
	}
}

type uploadInput struct {
	Title  string                `form:"title" validate:"required"`
	Avatar *multipart.FileHeader `form:"avatar" validate:"required"`
	Tags   []string              `form:"tag"`
}

func TestFormAndMultipartBinding(t *testing.T) {
	dir := t.TempDir()
	app := opengo.New()
	app.POST("/upload", func(c *opengo.Context) error {
		var in uploadInput
		if err := c.Bind(&in); err != nil {
			return err
		}
		if err := c.SaveUploadedFile(in.Avatar, dir, opengo.SafeFilename(in.Avatar.Filename)); err != nil {
			return err
		}
		return c.OK(map[string]any{"title": in.Title, "tags": in.Tags, "file": opengo.SafeFilename(in.Avatar.Filename)})
	})
	app.POST("/form", func(c *opengo.Context) error {
		var in struct {
			Name string `form:"name" validate:"required,min=2"`
			Age  int    `form:"age"`
		}
		if err := c.Bind(&in); err != nil {
			return err
		}
		return c.OK(in)
	})

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("title", "Me")
	_ = mw.WriteField("tag", "a")
	_ = mw.WriteField("tag", "b")
	fw, _ := mw.CreateFormFile("avatar", "../../etc/pa ss.png")
	_, _ = fw.Write([]byte("PNG"))
	_ = mw.Close()
	r := httptest.NewRequest("POST", "/upload", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"file":"pa_ss.png"`) || !strings.Contains(w.Body.String(), `"tags":["a","b"]`) {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pa_ss.png")); err != nil || string(b) != "PNG" {
		t.Fatalf("saved file: %q %v", b, err)
	}

	r = httptest.NewRequest("POST", "/form", strings.NewReader(url.Values{"name": {"x"}, "age": {"nope"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"field":"age"`) {
		t.Fatalf("form validation: %d %s", w.Code, w.Body)
	}
}

func TestSafeFilename(t *testing.T) {
	for in, want := range map[string]string{
		"../../etc/passwd": "passwd", `..\..\win.ini`: "win.ini", ".htaccess": "htaccess",
		"résumé 2026.pdf": "rsum_2026.pdf", "": "file", "...": "file",
	} {
		if got := opengo.SafeFilename(in); got != want {
			t.Errorf("SafeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBodyCachedForMultipleBinds(t *testing.T) {
	app := opengo.New()
	app.POST("/x", func(c *opengo.Context) error {
		raw, err := c.Body() // e.g. webhook signature check first
		if err != nil {
			return err
		}
		var in struct {
			N int `json:"n"`
		}
		if err := c.BindBody(&in); err != nil {
			return err
		}
		return c.String(200, string(raw)+"|"+string(rune('0'+in.N)))
	})
	if w := do(t, app, "POST", "/x", `{"n":7}`); w.Body.String() != `{"n":7}|7` {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestSSE(t *testing.T) {
	app := opengo.New()
	app.GET("/events", func(c *opengo.Context) error {
		s := c.SSE()
		_ = s.Send(opengo.SSEvent{ID: "1", Event: "order", Data: map[string]string{"status": "placed"}})
		_ = s.Send(opengo.SSEvent{Data: "line1\nline2", Retry: 3000})
		return s.Comment("ping")
	})
	w := do(t, app, "GET", "/events", "")
	want := "id: 1\nevent: order\ndata: {\"status\":\"placed\"}\n\nretry: 3000\ndata: line1\ndata: line2\n\n: ping\n\n"
	if w.Header().Get("Content-Type") != "text/event-stream" || w.Body.String() != want {
		t.Fatalf("sse:\n%q\nwant\n%q", w.Body.String(), want)
	}
}

type upperCodec struct{ opengo.StdJSON }

func (upperCodec) Marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	return bytes.ToUpper(b), err
}

func TestCustomJSONCodec(t *testing.T) {
	app := opengo.New(opengo.Config{JSON: upperCodec{}})
	app.GET("/", func(c *opengo.Context) error { return c.JSON(200, map[string]string{"a": "b"}) })
	if w := do(t, app, "GET", "/", ""); strings.TrimSpace(w.Body.String()) != `{"A":"B"}` {
		t.Fatalf("codec not used: %s", w.Body)
	}
}

// ---------------------------------------------------------------- OpenAPI

type Money struct {
	AmountMinor int64  `json:"amountMinor" validate:"min=0"`
	Currency    string `json:"currency" validate:"required,oneof=NGN USD" example:"NGN"`
}

type CreateItemIn struct {
	StoreID string   `param:"storeID" json:"-" validate:"uuid"`
	DryRun  bool     `query:"dryRun" json:"-" doc:"Validate without saving"`
	Tenant  string   `header:"X-Tenant-Id" json:"-" validate:"required"`
	Name    string   `json:"name" validate:"required,min=2,max=80"`
	Price   Money    `json:"price" validate:"required"`
	Tags    []string `json:"tags,omitempty" validate:"max=5"`
}

type ItemOut struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Price Money  `json:"price"`
}

func TestOpenAPIGeneration(t *testing.T) {
	app := opengo.New(opengo.Config{Name: "catalog", Version: "1.2.3"})
	api := app.Group("/api/v1")
	api.POST("/stores/{storeID}/items", opengo.Handle(func(ctx context.Context, in CreateItemIn) (ItemOut, error) {
		return ItemOut{}, nil
	})).Summary("Create item").Tags("items").Security("bearerAuth").Response(409, "Duplicate name", nil)
	api.GET("/stores/{storeID}/items", opengo.Handle(func(ctx context.Context, in struct {
		StoreID string `param:"storeID"`
		Page    int    `query:"page" validate:"min=1"`
	}) (opengo.Page[ItemOut], error) {
		return opengo.Page[ItemOut]{}, nil
	})).Name("items.list")
	api.DELETE("/items/{id:[0-9]+}", opengo.HandleCommand(func(ctx context.Context, in struct {
		ID int `param:"id"`
	}) error {
		return nil
	}, opengo.WithStatus(204))).Deprecated()
	api.GET("/legacy", text("x")).Hide()
	app.ServeOpenAPI("/openapi.json", opengo.OpenAPIConfig{BearerAuth: true, Servers: []string{"https://api.example.com"}})

	w := do(t, app, "GET", "/openapi.json", "")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	get := func(path ...string) any {
		var cur any = doc
		for _, p := range path {
			m, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("path %v: %T at %q", path, cur, p)
			}
			cur = m[p]
		}
		return cur
	}
	if get("openapi") != "3.1.0" || get("info", "title") != "catalog" || get("info", "version") != "1.2.3" {
		t.Fatalf("info: %v", get("info"))
	}
	paths := get("paths").(map[string]any)
	if _, ok := paths["/api/v1/legacy"]; ok {
		t.Error("hidden route documented")
	}
	if _, ok := paths["/openapi.json"]; ok {
		t.Error("spec route documented")
	}

	post := get("paths", "/api/v1/stores/{storeID}/items", "post").(map[string]any)
	if post["summary"] != "Create item" || post["operationId"] != "postApiV1StoresByStoreIDItems" {
		t.Errorf("post meta: %v %v", post["summary"], post["operationId"])
	}
	params, _ := json.Marshal(post["parameters"])
	for _, want := range []string{`"in":"path","name":"storeID","required":true,"schema":{"format":"uuid","type":"string"}`,
		`"description":"Validate without saving","in":"query","name":"dryRun"`, `"in":"header","name":"X-Tenant-Id","required":true`} {
		if !strings.Contains(string(params), want) {
			t.Errorf("params missing %s\n%s", want, params)
		}
	}
	body, _ := json.Marshal(get("paths", "/api/v1/stores/{storeID}/items", "post", "requestBody"))
	for _, want := range []string{`"name":{"maxLength":80,"minLength":2,"type":"string"}`, `"required":["name","price"]`,
		`"tags":{"items":{"type":"string"},"maxItems":5,"type":"array"}`, `"$ref":"#/components/schemas/Money"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("body missing %s\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "storeID") || strings.Contains(string(body), "dryRun") {
		t.Errorf("bound params leaked into body: %s", body)
	}
	resp, _ := json.Marshal(post["responses"])
	for _, want := range []string{`"201"`, `"400"`, `"401"`, `"403"`, `"409"`, `"default"`, `"$ref":"#/components/schemas/ItemOut"`, `SuccessEnvelope`} {
		if !strings.Contains(string(resp), want) {
			t.Errorf("responses missing %s\n%s", want, resp)
		}
	}
	money, _ := json.Marshal(get("components", "schemas", "Money"))
	if !strings.Contains(string(money), `"enum":["NGN","USD"]`) || !strings.Contains(string(money), `"examples":["NGN"]`) {
		t.Errorf("Money: %s", money)
	}

	list := get("paths", "/api/v1/stores/{storeID}/items", "get").(map[string]any)
	if list["operationId"] != "items.list" {
		t.Errorf("named op id = %v", list["operationId"])
	}
	listResp, _ := json.Marshal(list["responses"])
	if !strings.Contains(string(listResp), `"pagination":{"$ref":"#/components/schemas/PageMeta"}`) ||
		!strings.Contains(string(listResp), `"data":{"items":{"$ref":"#/components/schemas/ItemOut"},"type":"array"}`) {
		t.Errorf("page response: %s", listResp)
	}

	del := get("paths", "/api/v1/items/{id}", "delete").(map[string]any)
	delJSON, _ := json.Marshal(del)
	if del["deprecated"] != true || !strings.Contains(string(delJSON), `"204":{"description":"No Content"}`) ||
		!strings.Contains(string(delJSON), `"pattern":"^(?:[0-9]+)$"`) {
		t.Errorf("delete op: %s", delJSON)
	}
	if get("components", "securitySchemes", "bearerAuth", "scheme") != "bearer" {
		t.Error("bearer scheme missing")
	}
	_ = io.Discard
}

func TestMethodNotAllowedUnionsSiblingParamRoutes(t *testing.T) {
	app := opengo.New()
	ok := func(c *opengo.Context) error { return c.NoContent(http.StatusNoContent) }
	app.GET("/store/{storeId}", ok)
	app.PATCH("/store/{id}", ok)
	app.DELETE("/store/{id}/branches", ok)

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/store/42", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, want := rec.Header().Get("Allow"), "GET, HEAD, OPTIONS, PATCH"; got != want {
		t.Fatalf("Allow = %q, want %q", got, want)
	}
}
