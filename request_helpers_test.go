package opengo

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAsContextPreservesRequestAndLocalValues(t *testing.T) {
	type key struct{ id int }
	deadline := time.Now().Add(time.Minute)
	parent, cancel := context.WithDeadline(context.WithValue(context.Background(), key{1}, "parent"), deadline)
	defer cancel()
	app := New()
	c := app.NewHandlerContext(httptest.NewRecorder(), httptest.NewRequestWithContext(parent, "GET", "/", nil))
	c.Set("stringKey", "original")
	c.SetValue("stringKey", "updated")
	c.SetValue(key{1}, nil)
	c.SetValue(key{2}, 42)
	if value, ok := c.Get("stringKey"); !ok || value != "updated" {
		t.Fatalf("legacy store value = %v, %v", value, ok)
	}
	if value, ok := ValueForKey[int](c, key{2}); !ok || value != 42 {
		t.Fatalf("typed local value = %d, %v", value, ok)
	}
	if c.Context().Value(key{1}) != "parent" || c.Context().Value("stringKey") != nil {
		t.Fatal("local keys leaked into the existing request context")
	}
	ctx := c.AsContext()
	if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) || ctx.Done() != parent.Done() {
		t.Fatalf("adapted deadline or Done differs: %v, %v", got, ok)
	}
	if ctx.Value(key{1}) != nil || ctx.Value(key{2}) != 42 || ctx.Value("stringKey") != "updated" {
		t.Fatal("adapted context did not use local values")
	}
	if _, ok := c.GetValue([]string{"invalid"}); ok || ctx.Value([]string{"invalid"}) != nil {
		t.Fatal("looked up a noncomparable key")
	}
	c.DeleteValue(key{1})
	c.DeleteValue("stringKey")
	if c.AsContext().Value(key{1}) != "parent" || c.AsContext().Value("stringKey") != nil {
		t.Fatal("deletion did not uncover the parent or remove the local key")
	}
	copy := c.Copy()
	c.DeleteValue(key{2})
	if value, ok := copy.GetValue(key{2}); !ok || value != 42 {
		t.Fatalf("copied local store = %v, %v", value, ok)
	}
	c.Error(Validation("handler error"))
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) || c.Err() == nil || errors.Is(c.Err(), context.Canceled) {
		t.Fatalf("adapted cancellation = %v, handler error = %v", ctx.Err(), c.Err())
	}
	c.SetValue(key{2}, 99)
	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if c.AsContext().Value(key{2}) != nil || ctx.Value(key{2}) != 42 {
		t.Fatal("snapshot and recycled context shared local state")
	}
}

func TestRequestCollectionHelpers(t *testing.T) {
	values := url.Values{"tag": {"first", ""}, "empty": {""}, "filter[name]": {"opal", "other"}}
	for _, multipartBody := range []bool{false, true} {
		name := "urlencoded"
		var body bytes.Buffer
		media := "application/x-www-form-urlencoded"
		if multipartBody {
			name = "multipart"
			writer := multipart.NewWriter(&body)
			for key, entries := range values {
				for _, value := range entries {
					if err := writer.WriteField(key, value); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			media = writer.FormDataContentType()
		} else {
			body.WriteString(values.Encode())
		}
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/?tag=query&tag=&empty=&filter%5Bname%5D=query", &body)
			req.Header.Set("Content-Type", media)
			c := New().NewHandlerContext(httptest.NewRecorder(), req)
			if got, ok := c.GetPostFormArray("tag"); !ok || !slices.Equal(got, values["tag"]) || c.PostForm("tag") != "first" {
				t.Fatalf("form tag = %q, %v", got, ok)
			}
			if got, ok := c.GetPostFormMap("filter"); !ok || got["name"] != "opal" {
				t.Fatalf("form map = %v, %v", got, ok)
			}
			if got, ok := c.GetPostFormMap("missing"); ok || got == nil || len(got) != 0 {
				t.Fatalf("missing form map = %v, %v", got, ok)
			}
			if _, ok := c.GetPostFormArray("missing"); ok || c.DefaultPostForm("missing", "fallback") != "fallback" || c.DefaultPostForm("empty", "fallback") != "" {
				t.Fatal("body helpers did not distinguish absent and empty values")
			}
			if got, ok := c.GetQueryArray("tag"); !ok || !slices.Equal(got, []string{"query", ""}) {
				t.Fatalf("query tag = %q, %v", got, ok)
			}
			if got, ok := c.GetQueryMap("filter"); !ok || got["name"] != "query" {
				t.Fatalf("query map = %v, %v", got, ok)
			}
			if c.DefaultQuery("empty", "fallback") != "" || c.QueryDefault("empty", "fallback") != "fallback" {
				t.Fatal("query default helpers lost their distinct empty-value behavior")
			}
		})
	}
}

func TestSetAcceptedRequestOverride(t *testing.T) {
	type item struct{ Name string }
	app, child := New(), New()
	child.GET("/pick", func(c *Context) error {
		if c.Header("Accept") != MIMEJSON || c.Copy().NegotiateFormat(MIMEJSON, MIMEXML) != MIMEXML {
			t.Fatal("override changed Accept or was lost when mounted or copied")
		}
		return c.Negotiate(http.StatusOK, Negotiation{Data: item{"opal"}})
	})
	group := app.Group("/nested")
	group.Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) error {
			prefs := []string{"image/*", MIMEXML, "application/*"}
			c.SetAccepted(prefs...)
			prefs[1] = MIMEJSON
			return next(c)
		}
	})
	group.Mount("/child", child)
	app.GET("/reset", func(c *Context) error {
		c.SetAccepted(MIMEXML)
		if got := c.NegotiateFormat(MIMEJSON, MIMEXML); got != MIMEXML {
			t.Fatalf("ordered override = %q", got)
		}
		if got := c.NegotiateFormat(MIMEJSON); got != "" {
			t.Fatalf("unacceptable offer selected: %q", got)
		}
		c.SetAccepted("image/*", "text/*")
		if got := c.NegotiateFormat(MIMEJSON, MIMEText); got != MIMEText {
			t.Fatalf("wildcard override = %q", got)
		}
		c.SetAccepted()
		return c.String(http.StatusOK, c.NegotiateFormat(MIMEXML, MIMEJSON))
	})
	app.GET("/plain", func(c *Context) error { return c.String(http.StatusOK, c.NegotiateFormat(MIMEXML, MIMEJSON)) })
	for _, tc := range []struct {
		path, want string
	}{{"/nested/child/pick", "<Name>opal</Name>"}, {"/reset", MIMEJSON}, {"/plain", MIMEJSON}} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Accept", MIMEJSON)
		res := httptest.NewRecorder()
		app.ServeHTTP(res, req)
		if res.Code != 200 || !strings.Contains(res.Body.String(), tc.want) || req.Header.Get("Accept") != MIMEJSON {
			t.Fatalf("%s status=%d body=%q Accept=%q", tc.path, res.Code, res.Body.String(), req.Header.Get("Accept"))
		}
	}
}
