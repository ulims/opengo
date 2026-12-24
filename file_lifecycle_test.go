package opengo

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

func TestStaticConfinedRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "public")
	if err := os.MkdirAll(filepath.Join(root, "directory"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"public/file.txt": "abcdef", "public/index.html": "index", "outside.txt": "private fixture",
	} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	app := New()
	app.Static("/static", root)
	for _, tc := range []struct {
		method, target, byteRange, body string
		status                          int
	}{
		{"GET", "/static/", "", "index", 200},
		{"HEAD", "/static/file.txt", "", "", 200},
		{"GET", "/static/file.txt", "bytes=1-3", "bcd", 206},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		req.Header.Set("Range", tc.byteRange)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Errorf("%s %s: got %d %q, want %d %q", tc.method, tc.target, rec.Code, rec.Body, tc.status, tc.body)
		}
	}
	t.Run("symlinks", func(t *testing.T) {
		for destination, target := range map[string]string{
			"inside.txt": "file.txt", "external.txt": "../outside.txt", "directory/index.html": "../../outside.txt",
		} {
			if err := os.Symlink(filepath.FromSlash(target), filepath.Join(root, destination)); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("cannot create symlinks: %v", err)
				}
				t.Fatal(err)
			}
		}
		if rec := routeRequest(app, "GET", "/static/inside.txt"); rec.Code != 200 || rec.Body.String() != "abcdef" {
			t.Errorf("in-root symlink: %d %q", rec.Code, rec.Body)
		}
		for _, target := range []string{"/static/external.txt", "/static/directory/"} {
			if rec := routeRequest(app, "GET", target); rec.Code != 404 || strings.Contains(rec.Body.String(), "private fixture") {
				t.Errorf("out-of-root symlink at %s: %d %q", target, rec.Code, rec.Body)
			}
		}
	})
}

func TestUploadPublication(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "nested")
	if err := os.Mkdir(parent, 0o750); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join("nested", "file.txt")
	destination := filepath.Join(dir, name)
	if err := os.WriteFile(destination, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	check := func(want string) {
		t.Helper()
		if data, err := os.ReadFile(destination); err != nil || string(data) != want {
			t.Errorf("destination: got %q, %v, want %q", data, err, want)
		}
		if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 || entries[0].Name() != "file.txt" {
			t.Errorf("directory after save: %v, %v", entries, err)
		}
	}
	broken := errors.New("incomplete upload")
	if err := saveUpload(root, name, io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(broken))); !errors.Is(err, broken) {
		t.Fatalf("failed copy: %v", err)
	}
	check("original")
	if err := saveUpload(root, name, strings.NewReader("replacement")); err != nil {
		t.Fatal(err)
	}
	check("replacement")
	if after, err := os.Stat(destination); err != nil || after.Mode().Perm() != before.Mode().Perm() {
		t.Errorf("permissions after save: %v, %v", after, err)
	}
	if err := saveUpload(root, "new.txt", io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(broken))); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "nested" {
		t.Errorf("root after failed creation: %v, %v", entries, err)
	}
}

func uploadRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	var body strings.Builder
	w := multipart.NewWriter(&body)
	file, err := w.CreateFormFile("file", "sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "multipart spill fixture"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", target, strings.NewReader(body.String()))
	r.Header.Set("Content-Type", w.FormDataContentType())
	return r
}

func TestMultipartCleanupLifecycle(t *testing.T) {
	for _, scenario := range []string{"replace", "replace with parsed form", "redispatch", "mount", "middleware before next", "middleware after next", "wrapped handler", "borrowed", "error", "panic"} {
		t.Run(scenario, func(t *testing.T) {
			app := New(Config{MaxMultipartMemory: 1})
			var saved *multipart.FileHeader
			checkOpen := func() {
				t.Helper()
				if saved == nil {
					t.Fatal("missing uploaded file")
				}
				f, err := saved.Open()
				if err != nil {
					t.Fatalf("opening upload during request: %v", err)
				}
				f.Close()
			}
			parse := func(c *Context) error {
				var err error
				saved, err = c.FormFile("file")
				if err != nil {
					t.Fatal(err)
				}
				form := c.Request().MultipartForm
				t.Cleanup(func() { _ = form.RemoveAll() })
				checkOpen()
				return nil
			}
			parseHTTP := func(r *http.Request) {
				if err := r.ParseMultipartForm(1); err != nil {
					t.Fatal(err)
				}
				form := r.MultipartForm
				t.Cleanup(func() { _ = form.RemoveAll() })
				saved = form.File["file"][0]
				checkOpen()
			}
			req := uploadRequest(t, "/upload")
			h := HandlerFunc(parse)
			var panicValue any
			switch scenario {
			case "replace":
				h = func(c *Context) error {
					parseHTTP(c.Request())
					c.SetRequest(uploadRequest(t, "/upload"))
					checkOpen()
					return nil
				}
			case "replace with parsed form":
				h = func(c *Context) error {
					replacement := c.Request().Clone(c.Context())
					parseHTTP(replacement)
					c.SetRequest(replacement)
					return nil
				}
			case "redispatch":
				app.POST("/destination", parse)
				h = func(c *Context) error {
					err := c.Redispatch("/destination")
					checkOpen()
					return err
				}
			case "mount":
				child := New(Config{MaxMultipartMemory: 1})
				child.POST("/upload", parse)
				app.Mount("/child", child)
				app.Use(func(next HandlerFunc) HandlerFunc {
					return func(c *Context) error {
						err := next(c)
						checkOpen()
						return err
					}
				})
				req = uploadRequest(t, "/child/upload")
			case "middleware before next", "middleware after next":
				app.UseHTTP(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						forwarded := r.WithContext(r.Context())
						if scenario == "middleware before next" {
							parseHTTP(forwarded)
						}
						next.ServeHTTP(w, forwarded)
						if scenario == "middleware after next" {
							parseHTTP(forwarded)
						}
						checkOpen()
					})
				})
				h = func(*Context) error { return nil }
			case "wrapped handler":
				h = WrapFunc(func(_ http.ResponseWriter, r *http.Request) { parseHTTP(r) })
			case "borrowed":
				parseHTTP(req)
			case "error", "panic":
				h = func(c *Context) error {
					parse(c)
					if scenario == "panic" {
						panic(scenario)
					}
					return Internal("handler error")
				}
			}
			app.POST("/upload", h)
			func() {
				defer func() { panicValue = recover() }()
				app.ServeHTTP(httptest.NewRecorder(), req)
			}()
			if scenario == "panic" && panicValue != scenario || scenario != "panic" && panicValue != nil {
				t.Fatalf("unexpected panic result: %v", panicValue)
			}
			if scenario == "borrowed" {
				checkOpen()
				return
			}
			if saved == nil {
				t.Fatal("handler did not parse an upload")
			}
			if f, err := saved.Open(); !errors.Is(err, os.ErrNotExist) {
				if f != nil {
					f.Close()
				}
				t.Errorf("upload after request: got %v, want file removed", err)
			}
		})
	}
}
