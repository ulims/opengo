package opengo_test

import (
	"net/http"
	"testing"

	"github.com/ulims/opengo"
)

type ctxKey string

func TestSetContextValue(t *testing.T) {
	nestedRan := false
	app := opengo.New()
	app.Use(func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if c.ContextValue(ctxKey("a")) != nil {
				t.Error("value leaked from a previous pooled request")
			}
			c.SetContextValue(ctxKey("a"), 1)
			c.SetIdentity(opengo.Identity{RequestID: "r1"})
			return next(c)
		}
	})
	inner := opengo.New()
	inner.GET("/x", func(c *opengo.Context) error {
		nestedRan = true
		if c.ContextValue(ctxKey("a")) != 1 || c.Context().Value(ctxKey("a")) != 1 || c.RequestID() != "r1" {
			t.Errorf("nested app lost parent values: %v %q", c.ContextValue(ctxKey("a")), c.RequestID())
		}
		return c.String(200, "nested")
	})
	app.Mount("/inner", inner)
	app.GET("/v", func(c *opengo.Context) error {
		if c.ContextValue(ctxKey("a")) != 1 {
			t.Error("ContextValue before materialize")
		}
		ctx := c.Context() // materialize
		if ctx.Value(ctxKey("a")) != 1 || opengo.RequestIDFrom(ctx) != "r1" {
			t.Errorf("materialized ctx: %v %q", ctx.Value(ctxKey("a")), opengo.RequestIDFrom(ctx))
		}
		c.SetContextValue(ctxKey("a"), 2) // shadow after materialize
		c.SetContextValue(ctxKey("b"), "b")
		if c.ContextValue(ctxKey("a")) != 2 || c.Context().Value(ctxKey("a")) != 2 || c.Context().Value(ctxKey("b")) != "b" {
			t.Error("second materialize")
		}
		if ctx.Value(ctxKey("a")) != 1 {
			t.Error("an earlier context must not change")
		}
		// net/http code sees them through r.Context().
		opengo.WrapFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(ctxKey("b")) != "b" {
				t.Error("bridged request")
			}
		})(c)
		return nil
	})
	for range 3 {
		send(app, "GET", "/v", "")
		if rec := send(app, "GET", "/inner/x", ""); rec.Body.String() != "nested" || !nestedRan {
			t.Fatalf("mount: %d %s", rec.Code, rec.Body.String())
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("uncomparable key must panic")
		}
	}()
	app.GET("/bad", func(c *opengo.Context) error { c.SetContextValue([]int{1}, 1); return nil })
	send(app, "GET", "/bad", "")
}
