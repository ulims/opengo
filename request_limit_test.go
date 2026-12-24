package opengo

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestLimitThroughHandlers(t *testing.T) {
	app := New(Config{BodyLimit: 520})
	adapt := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.Clone(r.Context()))
		})
	}
	app.Use(FromHTTP(adapt))
	app.POST("/json", func(c *Context) error {
		var value struct{}
		return c.BindBody(&value)
	})
	app.POST("/form", func(c *Context) error {
		var value struct {
			Text string `form:"text"`
		}
		return c.BindForm(&value)
	})
	app.POST("/replace", func(c *Context) error {
		c.SetBodyLimit(-1)
		return readReplacementBody(c)
	}).BodyLimit(3)
	app.POST("/raw-default", WrapFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("default config changed raw reader behavior: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	app.Mount("/mounted", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	limited := app.Group("/limited")
	limited.Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) error {
			c.SetBodyLimit(3)
			return next(c)
		}
	})
	limited.Mount("/mounted", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	child := New()
	child.POST("/upload", readReplacementBody)
	limited.Mount("/app", child)
	for _, tc := range []struct {
		name, target, body, media string
		streamed                  bool
		want                      int
	}{
		{"declared json", "/json", "{}" + strings.Repeat(" ", 520), MIMEJSON, false, 413},
		{"streamed json trailing space", "/json", "{}" + strings.Repeat(" ", 520), MIMEJSON, true, 413},
		{"exact json budget", "/json", "{}" + strings.Repeat(" ", 518), MIMEJSON, true, 200},
		{"declared form", "/form", "text=" + strings.Repeat("a", 520), "application/x-www-form-urlencoded", false, 413},
		{"streamed form", "/form", "text=" + strings.Repeat("a", 520), "application/x-www-form-urlencoded", true, 413},
		{"replacement", "/replace", "abc", MIMEText, true, 413},
		{"mounted default", "/mounted/upload", strings.Repeat("a", 600), MIMEText, true, 200},
		{"mounted with limit", "/limited/mounted/upload", "abcd", MIMEText, true, 413},
		{"mounted app replacement", "/limited/app/upload", "abc", MIMEText, true, 413},
		{"raw default", "/raw-default", strings.Repeat("a", 600), MIMEText, false, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.media)
			if tc.streamed {
				r.ContentLength = -1
			}
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != tc.want || tc.want == 413 && !strings.Contains(w.Body.String(), CodePayloadTooLarge) {
				t.Fatalf("status = %d, want %d, body = %s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func readReplacementBody(c *Context) error {
	r := c.Request().Clone(c.Context())
	r.Body = io.NopCloser(strings.NewReader("over limit"))
	c.SetRequest(r)
	_, _ = io.Copy(io.Discard, r.Body)
	return nil
}

func TestExplicitBudgetAllowsLargeStandardForm(t *testing.T) {
	app := New()
	app.POST("/form", WrapFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm under explicit budget: %v", err)
			return
		}
		if len(r.PostForm.Get("text")) != 10<<20 {
			t.Errorf("unexpected form field size: %d", len(r.PostForm.Get("text")))
		}
		w.WriteHeader(http.StatusNoContent)
	})).BodyLimit(11 << 20)
	r := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("text="+strings.Repeat("a", 10<<20)))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Errorf("unexpected status: %d", w.Code)
	}
}
