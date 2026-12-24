package opengo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRecordErrorsAndRequestStore(t *testing.T) {
	app := New()
	app.GET("/record", func(c *Context) error {
		c.RecordError(errors.New("private"), 0, "detail")
		c.RecordError(errors.New("invalid"), ErrorTypePublic|ErrorTypeBind, nil)
		c.RecordError(nil, ErrorTypePrivate, nil)
		entries := c.RecordedErrors(ErrorTypeBind)
		if len(entries) != 1 || entries[0].Err.Error() != "invalid" || c.Err() != nil || c.Response().Committed() {
			t.Fatalf("recording changed the response or filter: %v", entries)
		}
		copy := c.Copy()
		entries = c.RecordedErrors(0)
		entries[0].Meta = "changed"
		if got := copy.RecordedErrors(ErrorTypePrivate); len(got) != 1 || got[0].Meta != "detail" {
			t.Fatalf("copied recorded errors = %v", got)
		}
		c.Set("tenant", 7)
		if id := MustValue[int](c, "tenant"); id != 7 {
			t.Errorf("tenant = %v", id)
		}
		c.Delete("tenant")
		if _, ok := Value[int](c, "tenant"); ok {
			t.Error("deleted value still exists")
		}
		return c.NoContent(http.StatusNoContent)
	})
	app.GET("/fresh", func(c *Context) error {
		if entries := c.RecordedErrors(0); len(entries) != 0 {
			t.Errorf("fresh request has recorded errors: %v", entries)
		}
		return c.NoContent(http.StatusNoContent)
	})
	for _, target := range []string{"/record", "/fresh"} {
		rec := routeRequest(app, "GET", target)
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("%s returned %d %q", target, rec.Code, rec.Body)
		}
	}
}

func TestStaticFileAndOptInDirectoryListing(t *testing.T) {
	fsys := fstest.MapFS{
		"files/hello.txt":         {Data: []byte("hello")},
		"files/<photo>.txt":       {Data: []byte("photo")},
		"files/nested/deeper.txt": {Data: []byte("deeper")},
		"indexed/index.html":      {Data: []byte("<h1>index</h1>")},
	}
	app := New(Config{RedirectTrailingSlash: true})
	app.StaticFS("/default", fsys)
	app.StaticFSWithOptions("/listed", fsys, StaticOptions{ListDirectories: true})
	app.StaticFileFS("/one", fsys, "files/hello.txt")
	for _, tc := range []struct {
		method, path string
		status       int
		want         string
	}{
		{"GET", "/default/files", 404, "NOT_FOUND"},
		{"GET", "/one", 200, "hello"},
		{"GET", "/listed/indexed", 200, "<h1>index</h1>"},
		{"GET", "/listed/files", 200, `href="/listed/files/%3Cphoto%3E.txt">&lt;photo&gt;.txt`},
		{"GET", "/listed/files/nested/deeper.txt", 200, "deeper"},
		{"HEAD", "/listed/files", 200, ""},
	} {
		rec := routeRequest(app, tc.method, tc.path)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) ||
			tc.method == "HEAD" && rec.Body.Len() != 0 {
			t.Errorf("%s %s: status %d, body %q, want %q", tc.method, tc.path, rec.Code, rec.Body, tc.want)
		}
	}
}

func TestUploadDirectoryModeAndConfinement(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "new")
	existing := filepath.Join(root, "existing")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	file, err := writer.CreateFormFile("upload", "payload.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "upload"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	app := New()
	app.POST("/", func(c *Context) error {
		header, err := c.FormFile("upload")
		if err != nil {
			return err
		}
		if err := c.SaveUploadedFileWithMode(header, dir, "file", 0o700); err != nil {
			return err
		}
		if err := c.SaveUploadedFileWithMode(header, existing, "file", 0o700); err != nil {
			return err
		}
		if err := c.SaveUploadedFileWithMode(header, dir, "../escaped", 0o700); err == nil {
			t.Error("upload escaped its root")
		}
		return c.NoContent(204)
	})
	req := httptest.NewRequest("POST", "/", &form)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("status %d, body %q", rec.Code, rec.Body)
	}
	created, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && created.Mode().Perm()&0o077 != 0 {
		t.Errorf("new directory mode = %o", created.Mode().Perm())
	}
	after, err := os.Stat(existing)
	if err != nil || after.Mode().Perm() != before.Mode().Perm() {
		t.Errorf("existing directory metadata changed: %v, %v", after, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "file")); err != nil || string(data) != "upload" {
		t.Errorf("saved file = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "escaped")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected escaped file state: %v", err)
	}
}

func TestStreamStepsAndJSONUseNumber(t *testing.T) {
	app := New(Config{JSONUseNumber: true})
	var steps int
	app.GET("/stream", func(c *Context) error {
		return c.StreamSteps(200, MIMEText, func(w io.Writer) (bool, error) {
			steps++
			_, err := io.WriteString(w, "step")
			return steps < 2, err
		})
	})
	if rec := routeRequest(app, "HEAD", "/stream"); rec.Code != 200 || rec.Body.Len() != 0 || steps != 0 {
		t.Fatalf("HEAD ran stream: %d %q, steps = %d", rec.Code, rec.Body, steps)
	}
	if rec := routeRequest(app, "GET", "/stream"); rec.Code != 200 || !rec.Flushed || rec.Body.String() != "stepstep" {
		t.Fatalf("stream: %d %q, flushed = %v", rec.Code, rec.Body, rec.Flushed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/", nil).WithContext(ctx)
	c := app.NewHandlerContext(httptest.NewRecorder(), req)
	err := c.StreamSteps(200, MIMEText, func(io.Writer) (bool, error) {
		cancel()
		return true, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("stream error = %v", err)
	}
	for _, useNumber := range []bool{false, true} {
		app := New(Config{JSONUseNumber: useNumber})
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"n":9007199254740993}`))
		c := app.NewHandlerContext(httptest.NewRecorder(), req)
		var dst map[string]any
		if err := c.Bind(&dst); err != nil {
			t.Fatal(err)
		}
		var want any = float64(9007199254740992)
		if useNumber {
			want = json.Number("9007199254740993")
		}
		if !reflect.DeepEqual(dst["n"], want) {
			t.Errorf("UseNumber=%v: got %T %v, want %T %v", useNumber, dst["n"], dst["n"], want, want)
		}
	}
}
