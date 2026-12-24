package opengo_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ulims/opengo"
)

type createOrderInput struct {
	StoreID  string   `param:"storeID" json:"-" validate:"required,uuid"`
	Tenant   string   `header:"X-Tenant-Id" json:"-"`
	DryRun   bool     `query:"dryRun" json:"-"`
	Tags     []string `query:"tag" json:"-"`
	Note     string   `json:"note" validate:"max=10"`
	Quantity int      `json:"quantity" validate:"required,min=1,max=50"`
	Email    string   `json:"email" validate:"email"`
	Status   string   `json:"status" validate:"oneof=draft placed"`
}

type order struct {
	StoreID  string   `json:"storeId"`
	Tenant   string   `json:"tenant"`
	DryRun   bool     `json:"dryRun"`
	Tags     []string `json:"tags"`
	Quantity int      `json:"quantity"`
}

const storeID = "3f2b1c9e-8d4a-4b6f-9e2d-1a2b3c4d5e6f"

func TestTypedHandleBindsAndRendersEnvelope(t *testing.T) {
	app := opengo.New()
	app.POST("/stores/{storeID}/orders", opengo.Handle(func(ctx context.Context, in createOrderInput) (order, error) {
		return order{StoreID: in.StoreID, Tenant: in.Tenant, DryRun: in.DryRun, Tags: in.Tags, Quantity: in.Quantity}, nil
	}, opengo.WithMessage("Order placed")))

	w := do(t, app, "POST", "/stores/"+storeID+"/orders?dryRun=true&tag=a,b&tag=c",
		`{"quantity":3,"email":"a@b.co"}`, "X-Tenant-Id", "acme")
	if w.Code != 201 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	env := decode(t, w)
	if !env.Success || env.Message != "Order placed" || env.StatusCode != 201 {
		t.Fatalf("env %+v", env)
	}
	got := fmt.Sprint(env.Data)
	for _, want := range []string{"storeId:" + storeID, "tenant:acme", "dryRun:true", "tags:[a b c]", "quantity:3"} {
		if !strings.Contains(got, want) {
			t.Errorf("data %s missing %s", got, want)
		}
	}
}

func TestBindValidationErrors(t *testing.T) {
	app := opengo.New()
	app.POST("/stores/{storeID}/orders", opengo.Handle(func(ctx context.Context, in createOrderInput) (order, error) {
		return order{}, nil
	}))

	cases := []struct {
		name, path, body string
		fields           []string
	}{
		{"bad uuid + missing qty", "/stores/nope/orders", `{"note":"x"}`, []string{"storeID:uuid", "quantity:required"}},
		{"rules", "/stores/" + storeID + "/orders", `{"quantity":99,"note":"this is too long","email":"bad","status":"x"}`,
			[]string{"note:max", "quantity:max", "email:email", "status:oneof"}},
		{"unknown field", "/stores/" + storeID + "/orders", `{"quantity":1,"storeID":"other"}`, []string{"storeID:unknown_field"}},
		{"wrong type", "/stores/" + storeID + "/orders", `{"quantity":"lots"}`, []string{"quantity:invalid_type"}},
		{"bad query", "/stores/" + storeID + "/orders?dryRun=maybe", `{"quantity":1}`, []string{"dryRun:invalid_type"}},
	}
	for _, tc := range cases {
		w := do(t, app, "POST", tc.path, tc.body)
		if w.Code != 400 {
			t.Errorf("%s: status %d %s", tc.name, w.Code, w.Body)
			continue
		}
		env := decode(t, w)
		if *env.ErrorCode != opengo.CodeValidationFailed {
			t.Errorf("%s: code %s", tc.name, *env.ErrorCode)
		}
		var got []string
		for _, f := range env.Errors {
			got = append(got, f.Field+":"+f.Code)
		}
		if strings.Join(got, ",") != strings.Join(tc.fields, ",") {
			t.Errorf("%s: fields %v, want %v", tc.name, got, tc.fields)
		}
	}

	if w := do(t, app, "POST", "/stores/"+storeID+"/orders", `{bad`); w.Code != 400 {
		t.Errorf("malformed: %d", w.Code)
	}
	w := do(t, app, "POST", "/stores/"+storeID+"/orders", `{"quantity":1}`, "Content-Type", "text/plain")
	if w.Code != 415 {
		t.Errorf("content-type: %d", w.Code)
	}
}

func TestBindBodyRequiredAndLimit(t *testing.T) {
	app := opengo.New(opengo.Config{BodyLimit: 16})
	app.POST("/x", func(c *opengo.Context) error {
		var in struct {
			Name string `json:"name"`
		}
		if err := c.BindBody(&in); err != nil {
			return err
		}
		return c.OK(in)
	})
	if w := do(t, app, "POST", "/x", ""); w.Code != 400 || decode(t, w).Message != "Request body is required" {
		t.Fatalf("empty body: %d %s", w.Code, w.Body)
	}
	if w := do(t, app, "POST", "/x", `{"name":"aaaaaaaaaaaaaaaaaaaaaaaa"}`); w.Code != 413 {
		t.Fatalf("limit: %d %s", w.Code, w.Body)
	}
}

type domainError struct {
	Code    string
	Message string
	Status  int
}

func (e *domainError) Error() string { return e.Message }

func TestErrorMapperAndInternalErrorsAreHidden(t *testing.T) {
	app := opengo.New(opengo.Config{
		// Map an application-defined error to a framework error.
		ErrorMapper: func(err error) *opengo.Error {
			var d *domainError
			if errors.As(err, &d) {
				return opengo.NewError(d.Status, d.Code, d.Message)
			}
			return nil
		},
	})
	app.GET("/domain", func(c *opengo.Context) error {
		return fmt.Errorf("usecase: %w", &domainError{"BusinessRuleException", "Store is closed", 422})
	})
	app.GET("/boom", func(c *opengo.Context) error { return errors.New("pq: password=hunter2 leaked") })
	app.GET("/timeout", func(c *opengo.Context) error { return context.DeadlineExceeded })

	env := decode(t, do(t, app, "GET", "/domain", ""))
	if env.StatusCode != 422 || *env.ErrorCode != opengo.CodeBusinessRule || env.Message != "Store is closed" {
		t.Fatalf("domain env %+v", env)
	}
	w := do(t, app, "GET", "/boom", "")
	if w.Code != 500 || strings.Contains(w.Body.String(), "hunter2") {
		t.Fatalf("internal leak: %d %s", w.Code, w.Body)
	}
	if w := do(t, app, "GET", "/timeout", ""); w.Code != http.StatusGatewayTimeout {
		t.Fatalf("timeout: %d", w.Code)
	}
}

func TestPaginatedAndEmpty(t *testing.T) {
	app := opengo.New()
	app.GET("/items", opengo.Handle(func(ctx context.Context, in struct {
		Page  int `query:"page"`
		Limit int `query:"limit"`
	}) (opengo.Page[string], error) {
		return opengo.Page[string]{Items: []string{"a", "b"}, Meta: opengo.OffsetPage(in.Page, in.Limit, 5)}, nil
	}))
	app.DELETE("/items/{id}", opengo.HandleCommand(func(ctx context.Context, in struct {
		ID string `param:"id"`
	}) error {
		return nil
	}))

	env := decode(t, do(t, app, "GET", "/items?page=2&limit=2", ""))
	meta := fmt.Sprint(env.Meta)
	for _, want := range []string{"page:2", "totalPages:3", "hasNextPage:true", "hasPreviousPage:true", "type:offset"} {
		if !strings.Contains(meta, want) {
			t.Errorf("meta %s missing %s", meta, want)
		}
	}
	w := do(t, app, "DELETE", "/items/1", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"data":null`) {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
}

func TestQueryAndParamHelpers(t *testing.T) {
	app := opengo.New()
	app.GET("/u/{id}", func(c *opengo.Context) error {
		id, err := c.ParamUUID("id")
		if err != nil {
			return err
		}
		n, err := c.QueryInt("n", 10)
		if err != nil {
			return err
		}
		return c.String(200, fmt.Sprintf("%s:%d", id, n))
	})
	if w := do(t, app, "GET", "/u/"+strings.ToUpper(storeID)+"?n=3", ""); w.Body.String() != storeID+":3" {
		t.Fatalf("got %q", w.Body.String())
	}
	if w := do(t, app, "GET", "/u/abc", ""); w.Code != 400 {
		t.Fatalf("got %d", w.Code)
	}
	if w := do(t, app, "GET", "/u/"+storeID+"?n=x", ""); w.Code != 400 {
		t.Fatalf("got %d", w.Code)
	}
}

func TestMinimalRenderer(t *testing.T) {
	app := opengo.New(opengo.Config{Renderer: opengo.MinimalRenderer{}})
	app.GET("/ok", func(c *opengo.Context) error { return c.OK(map[string]int{"n": 1}) })
	if w := do(t, app, "GET", "/ok", ""); strings.TrimSpace(w.Body.String()) != `{"data":{"n":1}}` {
		t.Fatalf("got %s", w.Body)
	}
	if w := do(t, app, "GET", "/missing", ""); !strings.Contains(w.Body.String(), `"code":"ROUTE_NOT_FOUND"`) {
		t.Fatalf("got %s", w.Body)
	}
}
