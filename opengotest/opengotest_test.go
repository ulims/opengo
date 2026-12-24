package opengotest_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/opengotest"
)

func TestDirectContextResolvesRouteWithoutMiddleware(t *testing.T) {
	app := opengo.New()
	failIfRun := func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			t.Error("direct context ran middleware")
			return next(c)
		}
	}
	app.Use(failIfRun)
	route := app.Group("/items", failIfRun).GET("/{id}", func(c *opengo.Context) error {
		return c.String(200, c.Param("id"))
	}, failIfRun)
	c, rec := opengotest.NewContext(t, app, httptest.NewRequest("GET", "/items/23", nil))
	if c.Route() != route || c.RoutePattern() != "/items/{id}" ||
		!strings.Contains(c.HandlerName(), "TestDirectContextResolvesRouteWithoutMiddleware") {
		t.Fatalf("route = %v, pattern = %q, handler = %q", c.Route(), c.RoutePattern(), c.HandlerName())
	}
	if got := route.MiddlewareNames(); len(got) != 3 || got[0] == "" {
		t.Fatalf("middleware names = %v", got)
	}
	if err := c.Handler()(c); err != nil || rec.Code != 200 || rec.Body.String() != "23" {
		t.Fatalf("direct handler returned %d %q, %v", rec.Code, rec.Body, err)
	}
}

type in struct {
	ID   string `param:"id" json:"-" validate:"uuid"`
	Name string `json:"name" validate:"required"`
}

type out struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func TestClient(t *testing.T) {
	app := opengo.New()
	app.PUT("/items/{id}", opengo.Handle(func(_ context.Context, i in) (out, error) {
		return out(i), nil
	}, opengo.WithMessage("Saved")))

	tc := opengotest.New(t, app).WithHeader("X-Tenant-Id", "acme")
	var got out
	tc.PUT("/items/3f2b1c9e-8d4a-4b6f-9e2d-1a2b3c4d5e6f").JSON(map[string]string{"name": "Rice"}).
		Expect(200).
		ExpectSuccess().
		ExpectMessage("Saved").
		Data(&got)
	if got.Name != "Rice" || got.ID == "" {
		t.Fatalf("data = %+v", got)
	}
	tc.PUT("/items/nope").JSON(`{}`).
		Expect(400).
		ExpectErrorCode(opengo.CodeValidationFailed).
		ExpectField("id", "uuid").
		ExpectField("name", "required")
	tc.GET("/missing").Expect(404).ExpectErrorCode(opengo.CodeRouteNotFound)
}
