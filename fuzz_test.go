package opengo

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func FuzzEscapedRouteParam(f *testing.F) {
	f.Add("plain")
	f.Add("café/a?b#c%20")
	app := New(Config{UseEscapedPath: true})
	app.GET("/items/{id}", func(c *Context) error {
		return c.String(http.StatusOK, c.Param("id"))
	})
	f.Fuzz(func(t *testing.T, value string) {
		if value == "" || len(value) > 1024 {
			return
		}
		r := httptest.NewRequest(http.MethodGet, "/items/"+url.PathEscape(value), nil)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Body.String() != value {
			t.Fatalf("route parameter: status %d, got %q, want %q", w.Code, w.Body.String(), value)
		}
	})
}

func FuzzMapFormScalar(f *testing.F) {
	f.Add(" 17 ", " sample ")
	f.Add("32768", "")
	f.Fuzz(func(t *testing.T, number, name string) {
		if len(number)+len(name) > 1024 || strings.TrimSpace(number) == "" {
			return
		}
		var got struct {
			Number int16  `form:"number"`
			Name   string `form:"name"`
		}
		want, parseErr := strconv.ParseInt(strings.TrimSpace(number), 10, 16)
		err := MapFormWithTag(&got, map[string][]string{"number": {number}, "name": {name}}, "form")
		if (err != nil) != (parseErr != nil) {
			t.Fatalf("mapping error %v, integer parse error %v", err, parseErr)
		}
		if err == nil && (got.Number != int16(want) || got.Name != strings.TrimSpace(name)) {
			t.Fatalf("mapped %+v, want number %d and name %q", got, want, strings.TrimSpace(name))
		}
	})
}
