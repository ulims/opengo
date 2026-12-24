package opengo

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type testMediaCodec struct{}

func (testMediaCodec) Marshal(v any) ([]byte, error)   { return json.Marshal(v) }
func (testMediaCodec) Unmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func TestRegisteredCodec(t *testing.T) {
	const media = "application/vnd.test"
	codecs := map[string]MediaCodec{"Application/Vnd.Test": testMediaCodec{}}
	app := New(Config{Codecs: codecs, BodyLimit: 25})
	clear(codecs)
	clear(app.Config().Codecs)
	type input struct {
		ID   string `param:"id" json:"id"`
		Name string `json:"name" validate:"required"`
	}
	app.POST("/{id}", func(c *Context) error {
		var first, second input
		if err := c.Bind(&first); err != nil {
			return err
		}
		if err := c.Bind(&second); err != nil {
			return err
		}
		if first != second || first.ID != "path" {
			return Internal("cached decoding or binding precedence changed")
		}
		return c.Negotiate(200, Negotiation{
			Data: "json response", CodecData: map[string]any{media: first},
		})
	})
	for _, tc := range []struct {
		contentType string
		accept      []string
		body        string
		status      int
		want        string
	}{
		{media + "; charset=utf-8", []string{"application/json;q=0.1", media}, `{"id":"body","name":"ok"}`, 200, `{"id":"path","name":"ok"}`},
		{media, nil, `{"name":"ok"}`, 200, `"json response"`},
		{media, []string{media + ";q=0,*/*;q=0.5"}, `{"name":"ok"}`, 200, `"json response"`},
		{media, []string{"image/png"}, `{"name":"ok"}`, 406, "NOT_ACCEPTABLE"},
		{media, nil, `{"name":`, 400, "Invalid request body"},
		{media, nil, `{}`, 400, `"field":"name"`},
		{media, nil, `{"name":"exceeds the request body limit"}`, 413, "PAYLOAD_TOO_LARGE"},
		{"application/unknown", nil, `{"name":"ok"}`, 415, "UNSUPPORTED_MEDIA_TYPE"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/path", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		for _, accept := range tc.accept {
			req.Header.Add("Accept", accept)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%+v: status %d, response %s", tc, rec.Code, rec.Body)
		}
		if rec.Code == 200 && strings.HasPrefix(tc.want, "{") &&
			(rec.Header().Get("Content-Type") != media || rec.Header().Get("Vary") != "Accept") {
			t.Errorf("unexpected negotiation headers: %v", rec.Header())
		}
	}
}

func TestPlainTextBind(t *testing.T) {
	app := New(Config{BodyLimit: 8})
	app.POST("/", func(c *Context) error {
		type namedByte byte
		type text string
		var raw []namedByte
		if err := c.BindPlain(&raw); err != nil {
			return err
		}
		raw[0] = '!'
		var original text
		if err := c.Bind(&original); err != nil {
			return err
		}
		return c.String(200, string(original))
	})
	for _, tc := range []struct {
		body, contentType string
		status            int
		want              string
	}{
		{" x\n ", MIMEText + "; charset=utf-8", 200, " x\n "},
		{"", MIMEText, 400, "Request body is required"},
		{"over the limit", MIMEText, 413, "PAYLOAD_TOO_LARGE"},
		{"value", MIMEJSON, 415, "UNSUPPORTED_MEDIA_TYPE"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%+v: status %d, response %s", tc, rec.Code, rec.Body)
		}
	}
}

func TestJSONRenderingOptions(t *testing.T) {
	app := New(Config{SecureJSONPrefix: ")]}',\n"})
	app.GET("/indented", func(c *Context) error { return c.IndentedJSON(200, map[string]int{"count": 2}) })
	app.GET("/ascii", func(c *Context) error { return c.ASCIIJSON(200, "é🌍") })
	app.GET("/pure", func(c *Context) error { return c.PureJSON(200, map[string]string{"html": "<b>hi</b>"}) })
	app.GET("/normal", func(c *Context) error { return c.JSON(200, map[string]string{"html": "<b>hi</b>"}) })
	app.GET("/array", func(c *Context) error { return c.SecureJSON(200, []int{1, 2}) })
	app.GET("/object", func(c *Context) error { return c.SecureJSON(200, map[string]int{"count": 2}) })
	app.GET("/jsonp", func(c *Context) error { return c.JSONP(200, c.Query("cb"), "</script>") })
	for _, tc := range []struct {
		path, want string
		status     int
	}{
		{"/indented", "{\n    \"count\": 2\n}", 200},
		{"/ascii", `"\u00e9\ud83c\udf0d"`, 200},
		{"/pure", `{"html":"<b>hi</b>"}` + "\n", 200},
		{"/normal", `{"html":"\u003cb\u003ehi\u003c/b\u003e"}` + "\n", 200},
		{"/array", ")]}',\n[1,2]", 200},
		{"/object", `{"count":2}`, 200},
		{"/jsonp?cb=callback1", `/**/callback1("\u003c/script\u003e");`, 200},
		{"/jsonp?cb=callback%28%29", "", 400},
		{"/jsonp?cb=import", "", 400},
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status || tc.want != "" && rec.Body.String() != tc.want {
			t.Errorf("%s: status %d, response %q", tc.path, rec.Code, rec.Body)
		}
		if strings.HasPrefix(tc.path, "/jsonp") && tc.status == 200 &&
			rec.Header().Get("Content-Type") != "application/javascript; charset=utf-8" {
			t.Errorf("JSONP content type = %q", rec.Header().Get("Content-Type"))
		}
	}
}

func TestBufferedRendererPDFAndReader(t *testing.T) {
	app := New(Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.GET("/render", func(c *Context) error {
		return c.Render(201, "application/example", ResponseRendererFunc(func(w io.Writer) error {
			_, err := io.WriteString(w, "rendered")
			return err
		}))
	})
	app.GET("/failed", func(c *Context) error {
		return c.Render(201, MIMEText, ResponseRendererFunc(func(w io.Writer) error {
			_, _ = io.WriteString(w, "partial output")
			return errors.New("failed")
		}))
	})
	app.GET("/pdf", func(c *Context) error { return c.PDF(200, []byte("%PDF-1.7")) })
	app.GET("/download", func(c *Context) error {
		r := strings.NewReader("pdf surplus")
		err := c.DataFromReader(200, 3, MIMEPDF, r, http.Header{"X-Test": {"a", "b"}})
		if c.Method() == http.MethodHead && r.Len() != len("pdf surplus") {
			t.Error("HEAD consumed the reader")
		}
		return err
	})
	for _, tc := range []struct {
		method, path, media, body string
		status                    int
	}{
		{"GET", "/render", "application/example", "rendered", 201},
		{"GET", "/failed", hJSON[0], "", 500},
		{"GET", "/pdf", MIMEPDF, "%PDF-1.7", 200},
		{"HEAD", "/pdf", MIMEPDF, "", 200},
		{"GET", "/download", MIMEPDF, "pdf", 200},
		{"HEAD", "/download", MIMEPDF, "", 200},
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status || rec.Header().Get("Content-Type") != tc.media ||
			tc.status != 500 && rec.Body.String() != tc.body || strings.Contains(rec.Body.String(), "partial output") {
			t.Errorf("%+v: status %d, headers %v, response %s", tc, rec.Code, rec.Header(), rec.Body)
		}
		if tc.path == "/download" && (rec.Header().Get("Content-Length") != "3" || len(rec.Header().Values("X-Test")) != 2) {
			t.Errorf("download headers = %v", rec.Header())
		}
	}
}

func TestHTMLReloadAndDelimiters(t *testing.T) {
	file := filepath.Join(t.TempDir(), "index.html")
	writePage := func(data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePage("first [[.]]")
	reload := New(Config{ReloadHTML: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	cached := New()
	for _, app := range []*App{reload, cached} {
		app.SetHTMLDelims("[[", "]]")
		app.LoadHTMLFiles(file)
		app.GET("/", func(c *Context) error { return c.HTML(200, "index.html", "<tag>") })
	}
	writePage("second [[.]]")
	for app, expected := range map[*App]string{reload: "second &lt;tag&gt;", cached: "first &lt;tag&gt;"} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != 200 || rec.Body.String() != expected {
			t.Errorf("status %d, response %q, want %q", rec.Code, rec.Body, expected)
		}
	}
	writePage("partial [[.")
	rec := httptest.NewRecorder()
	reload.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "partial") {
		t.Errorf("parse failure: status %d, response %s", rec.Code, rec.Body)
	}
}
