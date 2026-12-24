package opengo_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ulims/opengo"
)

func TestRouteTimeoutOverridesInherited(t *testing.T) {
	app := opengo.New()
	app.Use(func(next opengo.HandlerFunc) opengo.HandlerFunc { // app-wide 10ms deadline
		return func(c *opengo.Context) error {
			ctx, cancel := context.WithTimeout(c.Context(), 10*time.Millisecond)
			defer cancel()
			c.SetContext(ctx)
			return next(c)
		}
	})
	wait := func(d time.Duration) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			select {
			case <-time.After(d):
				return c.String(200, "done")
			case <-c.Context().Done():
				return c.Context().Err()
			}
		}
	}
	app.GET("/inherited", wait(50*time.Millisecond))
	app.GET("/longer", wait(50*time.Millisecond)).Timeout(time.Second)
	app.GET("/shorter", wait(50*time.Millisecond)).Timeout(time.Millisecond)
	app.GET("/none", wait(50*time.Millisecond)).Timeout(0)

	// A client disconnect still cancels a route with its own deadline.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var disconnectErr error
	app.GET("/disconnect", func(c *opengo.Context) error {
		routeCtx := c.Context()
		cancel()
		select {
		case <-routeCtx.Done():
			disconnectErr = routeCtx.Err()
		case <-time.After(2 * time.Second):
		}
		return c.NoContent(http.StatusNoContent)
	}).Timeout(30 * time.Second)
	for path, want := range map[string]int{"/inherited": 504, "/longer": 200, "/shorter": 504, "/none": 200} {
		if rec := send(app, "GET", path, ""); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	req := httptest.NewRequest("GET", "/disconnect", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if !errors.Is(disconnectErr, context.Canceled) {
		t.Fatalf("route context after client disconnect = %v, want context.Canceled", disconnectErr)
	}
}

func TestRouteBodyLimitUseMeta(t *testing.T) {
	app := opengo.New(opengo.Config{BodyLimit: 8})
	echo := func(c *opengo.Context) error {
		b, err := c.Body()
		if err != nil {
			return err
		}
		return c.String(200, strconv.Itoa(len(b)))
	}
	app.POST("/small", echo)
	app.POST("/upload", echo).BodyLimit(1 << 10)
	app.POST("/tiny", echo).BodyLimit(2)
	body := strings.Repeat("x", 100)
	if rec := send(app, "POST", "/small", body); rec.Code != 413 {
		t.Errorf("app limit: %d", rec.Code)
	}
	if rec := send(app, "POST", "/upload", body); rec.Code != 200 || rec.Body.String() != "100" {
		t.Errorf("raised: %d %s", rec.Code, rec.Body.String())
	}
	if rec := send(app, "POST", "/tiny", "abc"); rec.Code != 413 {
		t.Errorf("lowered: %d", rec.Code)
	}

	var order []string
	tag := func(name string) opengo.Middleware {
		return func(next opengo.HandlerFunc) opengo.HandlerFunc {
			return func(c *opengo.Context) error { order = append(order, name); return next(c) }
		}
	}
	scopes := func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if need, _ := c.Route().Value("scope").(string); need != "" && c.Header("X-Scope") != need {
				return opengo.Forbidden("missing scope " + need)
			}
			return next(c)
		}
	}
	g := app.Group("/g", tag("group"))
	g.Use(scopes)
	g.GET("/admin", func(c *opengo.Context) error { order = append(order, "handler"); return c.String(200, "ok") }, tag("route")).
		Use(tag("late")).
		Meta("scope", "admin")
	if rec := send(app, "GET", "/g/admin", ""); rec.Code != 403 {
		t.Fatalf("meta-driven middleware: %d", rec.Code)
	}
	order = nil
	if rec := send(app, "GET", "/g/admin", "", "X-Scope", "admin"); rec.Code != 200 ||
		strings.Join(order, ",") != "group,route,late,handler" {
		t.Fatalf("Use order: %v (%d)", order, rec.Code)
	}
	if v := (*opengo.Route)(nil).Value("x"); v != nil {
		t.Fatal("nil route Value")
	}
}

type loginIn struct {
	User string `json:"user" validate:"required"`
}
type session struct {
	User string `json:"user"`
}

func TestHandleCtxAndBindAs(t *testing.T) {
	app := opengo.New()
	app.POST("/login", opengo.HandleCtx(func(c *opengo.Context, in loginIn) (session, error) {
		if in.User == "blocked" {
			return session{}, opengo.Forbidden("blocked")
		}
		c.SetCookie(&http.Cookie{Name: "sid", Value: "s-" + in.User})
		return session{User: in.User}, nil
	}))
	app.POST("/raw", func(c *opengo.Context) error {
		in, err := opengo.BindAs[loginIn](c)
		if err != nil {
			return err
		}
		return c.String(200, in.User)
	})
	rec := send(app, "POST", "/login", `{"user":"ada"}`, "Content-Type", "application/json")
	var env struct {
		StatusCode int     `json:"statusCode"`
		Data       session `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if rec.Code != 201 || env.Data.User != "ada" || !strings.Contains(rec.Header().Get("Set-Cookie"), "sid=s-ada") {
		t.Fatalf("HandleCtx: %d %s %q", rec.Code, rec.Body.String(), rec.Header().Get("Set-Cookie"))
	}
	if rec := send(app, "POST", "/login", `{}`, "Content-Type", "application/json"); rec.Code != 400 {
		t.Fatalf("HandleCtx validation: %d", rec.Code)
	}
	if rec := send(app, "POST", "/login", `{"user":"blocked"}`, "Content-Type", "application/json"); rec.Code != 403 {
		t.Fatalf("HandleCtx error: %d", rec.Code)
	}
	if rec := send(app, "POST", "/raw", `{"user":"bo"}`, "Content-Type", "application/json"); rec.Body.String() != "bo" {
		t.Fatalf("BindAs: %s", rec.Body.String())
	}
}

func TestRouteErrorsInOpenAPI(t *testing.T) {
	errOut := &opengo.Error{Status: 409, Code: "OUT_OF_STOCK", Message: "Item is out of stock"}
	errClosed := &opengo.Error{Status: 409, Code: "STORE_CLOSED", Message: "Store is closed"}
	app := opengo.New()
	app.POST("/orders", opengo.HandleCtx(func(c *opengo.Context, in loginIn) (session, error) { return session{}, nil })).
		Errors(errOut, errClosed, opengo.ErrPayloadTooLarge)
	b, err := json.Marshal(app.OpenAPI(opengo.OpenAPIConfig{Title: "t", Version: "1"}))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"OUT_OF_STOCK: Item is out of stock; STORE_CLOSED: Store is closed", `"413"`} {
		if !strings.Contains(s, want) {
			t.Errorf("OpenAPI missing %q", want)
		}
	}
}

func TestAppMiddlewareSeesRoute(t *testing.T) {
	app := opengo.New()
	var seen []string
	app.Use(func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			seen = append(seen, c.RoutePattern()+"|"+c.Param("id"))
			if m := c.Header("X-HTTP-Method-Override"); m != "" {
				c.Request().Method = m // a method-override middleware
			}
			return next(c)
		}
	})
	app.GET("/items/{id}", func(c *opengo.Context) error { return c.String(200, "get "+c.Param("id")) })
	app.DELETE("/items/{id}", func(c *opengo.Context) error { return c.String(200, "delete "+c.Param("id")) })
	app.GET("/only-get", func(c *opengo.Context) error { return c.String(200, "x") })

	if rec := send(app, "GET", "/items/7", ""); rec.Body.String() != "get 7" {
		t.Fatalf("get: %s", rec.Body.String())
	}
	if rec := send(app, "POST", "/items/7", "", "X-HTTP-Method-Override", "DELETE"); rec.Code != 200 || rec.Body.String() != "delete 7" {
		t.Fatalf("override must re-route: %d %s", rec.Code, rec.Body.String())
	}
	if rec := send(app, "POST", "/only-get", ""); rec.Code != 405 || rec.Header().Get("Allow") == "" {
		t.Fatalf("405: %d %q", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := send(app, "GET", "/nope", ""); rec.Code != 404 {
		t.Fatalf("404: %d", rec.Code)
	}
	want := "/items/{id}|7,|,|,|" // the POST matched nothing until the override re-routed it
	if got := strings.Join(seen, ","); got != want {
		t.Fatalf("middleware saw %s, want %s", got, want)
	}
}
