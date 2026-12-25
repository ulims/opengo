package opengo_test

import (
	"encoding/hex"
	"github.com/ulims/opengo"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStaticRootContract(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	a := opengo.New()
	a.Static("/assets", root)
	get := func(name string) int {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", "/assets/"+name, nil))
		if w.Code == 200 && w.Body.String() != "ready" {
			t.Fatal("unexpected content")
		}
		return w.Code
	}
	if get("") != 200 || get("missing") != 404 {
		t.Fatal("static index or missing file contract changed")
	}
	t.Run("confinement", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "fixture.txt")
		if err := os.WriteFile(other, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(root, "link")); err != nil {
			t.Skip(err)
		}
		if code := get("link"); code != 403 && code != 404 {
			t.Fatalf("unexpected status %d", code)
		}
	})
}

func FuzzRouteIsolation(f *testing.F) {
	f.Add([]byte("one"), []byte("two"))
	f.Add([]byte{}, []byte{255})
	a := opengo.New()
	a.GET("/items/{id}", func(c *opengo.Context) error { return c.String(200, c.Param("id")) })
	a.GET("/summary", func(c *opengo.Context) error { return c.String(200, c.Param("id")) })
	f.Fuzz(func(t *testing.T, x, y []byte) {
		if len(x)+len(y) > 2048 {
			return
		}
		for _, v := range [][]byte{x, y} {
			id := "k" + hex.EncodeToString(v)
			for _, tc := range []struct{ path, want string }{{"/items/" + id, id}, {"/summary", ""}} {
				w := httptest.NewRecorder()
				a.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
				if w.Code != 200 || w.Body.String() != tc.want {
					t.Fatalf("status %d got %q want %q", w.Code, w.Body.String(), tc.want)
				}
			}
		}
	})
}
