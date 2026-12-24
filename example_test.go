package opengo_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"

	"github.com/ulims/opengo"
)

// A handler returns an error; the app renders it, or the response, in one
// JSON envelope.
func Example() {
	app := opengo.New(opengo.Config{Name: "catalog"})
	app.GET("/hello/{name}", func(c *opengo.Context) error {
		return c.JSON(200, map[string]string{"hello": c.Param("name")})
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/hello/ada", nil))
	fmt.Println(rec.Code, strings.TrimSpace(rec.Body.String()))
	// Output: 200 {"hello":"ada"}
}

type CreateItem struct {
	StoreID string `param:"storeID" json:"-" validate:"required"`
	Name    string `json:"name" validate:"required"`
}

type Item struct {
	StoreID string `json:"storeId"`
	Name    string `json:"name"`
}

// Handle binds and validates the input, calls a use case that knows nothing
// about HTTP, and renders its result. POST answers 201.
func ExampleHandle() {
	createItem := func(ctx context.Context, in CreateItem) (Item, error) {
		return Item{StoreID: in.StoreID, Name: in.Name}, nil
	}
	app := opengo.New()
	app.POST("/stores/{storeID}/items", opengo.Handle(createItem))

	for _, body := range []string{`{"name":"Rice"}`, `{}`} {
		req := httptest.NewRequest("POST", "/stores/s1/items", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)

		var env struct {
			Success   bool   `json:"success"`
			ErrorCode string `json:"errorCode"`
			Data      Item   `json:"data"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		fmt.Println(rec.Code, env.Success, env.ErrorCode, env.Data)
	}
	// Output:
	// 201 true  {s1 Rice}
	// 400 false VALIDATION_FAILED { }
}

// Negotiate picks the representation from the Accept header.
func ExampleContext_Negotiate() {
	type Price struct {
		Amount int `json:"amount" xml:"amount"`
	}
	app := opengo.New()
	app.GET("/price", func(c *opengo.Context) error {
		return c.Negotiate(200, opengo.Negotiation{Data: Price{Amount: 42}})
	})
	for _, accept := range []string{"application/xml", "application/json;q=0.5, */*;q=0.1"} {
		req := httptest.NewRequest("GET", "/price", nil)
		req.Header.Set("Accept", accept)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		fmt.Println(rec.Header().Get("Content-Type"), "|", strings.TrimSpace(rec.Body.String()))
	}
	// Output:
	// application/xml; charset=utf-8 | <Price><amount>42</amount></Price>
	// application/json; charset=utf-8 | {"amount":42}
}

// Route metadata lets one middleware enforce a policy declared per route.
func ExampleRoute_Meta() {
	requireScope := func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if need, _ := c.Route().Value("scope").(string); need != "" && c.Header("X-Scope") != need {
				return opengo.Forbidden("missing scope " + need)
			}
			return next(c)
		}
	}
	app := opengo.New()
	app.Use(requireScope)
	app.DELETE("/stores/{id}", func(c *opengo.Context) error { return c.NoContent(204) }).
		Meta("scope", "stores:admin")

	for _, scope := range []string{"", "stores:admin"} {
		req := httptest.NewRequest("DELETE", "/stores/1", nil)
		req.Header.Set("X-Scope", scope)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		fmt.Println(rec.Code)
	}
	// Output:
	// 403
	// 204
}
