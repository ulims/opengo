package opengo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTaggedBindingOptions(t *testing.T) {
	type input struct {
		ID     string    `param:"id" json:"id"`
		Page   int       `query:"page,default=2" json:"page" validate:"required,min=1"`
		Label  string    `query:"label,default=unknown"`
		Pair   [2]int    `query:"pair,default=6;7" collection_format:"pipes"`
		Tags   []string  `query:"tags" collection_format:"multi"`
		Legacy []string  `query:"legacy"`
		CSV    []string  `query:"csv" collection_format:"csv"`
		Spaces []int     `query:"spaces" collection_format:"ssv"`
		Tabs   []int     `query:"tabs" collection_format:"tsv"`
		Date   time.Time `query:"date" time_format:"2006-01-02" time_utc:"true"`
		Epoch  time.Time `header:"X-Epoch" time_format:"unixMilli"`
	}
	app := New()
	app.POST("/items/{id}", func(c *Context) error {
		var in input
		if err := c.Bind(&in); err != nil {
			return err
		}
		return c.JSON(http.StatusOK, in)
	})

	call := func(query, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/items/path?"+query, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Epoch", "1234")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	rec := call("pair=8%7C9&label=&tags=a%2Cb&tags=c&legacy=a%2C%2Cb&legacy=c&csv=a%2C%2Cb&spaces=1+2&tabs=3%094&date=2026-12-15", `{"id":"body","page":4}`)
	var got input
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, response %s, decode error %v", rec.Code, rec.Body, err)
	}
	want := input{
		ID: "path", Page: 4, Pair: [2]int{8, 9}, Tags: []string{"a,b", "c"},
		Legacy: []string{"a", "b", "c"}, CSV: []string{"a", "", "b"}, Spaces: []int{1, 2}, Tabs: []int{3, 4},
		Date: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), Epoch: time.UnixMilli(1234).UTC(),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bound input = %#v, want %#v", got, want)
	}

	rec = call("", "")
	got = input{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil ||
		got.Page != 2 || got.Label != "unknown" || got.Pair != [2]int{6, 7} {
		t.Fatalf("defaults: status %d, response %s, decode error %v", rec.Code, rec.Body, err)
	}
	for _, query := range []string{"pair=8", "pair=8%7Cbad", "date=15-12-2026", "page="} {
		rec = call(query, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_type"`) {
			t.Errorf("query %q: status %d, response %s", query, rec.Code, rec.Body)
		}
	}
}

func TestOversizedFormCannotBeRebound(t *testing.T) {
	app := New(Config{BodyLimit: 6})
	app.POST("/", func(c *Context) error {
		var in struct {
			Name string `form:"name,default=anonymous"`
		}
		for range 2 {
			if err := c.Bind(&in); !errors.Is(err, ErrPayloadTooLarge) {
				t.Fatalf("Bind returned %v, want ErrPayloadTooLarge", err)
			}
		}
		return ErrPayloadTooLarge
	})
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("name=too-long"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, response %s", rec.Code, rec.Body)
	}
}

func TestFormDefaultsAndBracketedValues(t *testing.T) {
	app := New()
	app.POST("/", func(c *Context) error {
		var in struct {
			Count int `form:",default=3"`
		}
		if err := c.Bind(&in); err != nil {
			return err
		}
		if in.Count != 3 {
			t.Errorf("Count = %d, want 3", in.Count)
		}
		if got := c.QueryMap("filter"); !reflect.DeepEqual(got, map[string]string{"owner": "alex"}) {
			t.Errorf("QueryMap = %v", got)
		}
		if value, ok := c.GetQuery("empty"); value != "" || !ok {
			t.Errorf("empty query value = %q, present = %t", value, ok)
		}
		if _, ok := c.GetQuery("absent"); ok {
			t.Error("missing query key reported present")
		}
		if c.Request().ContentLength > 0 {
			if got := c.PostFormMap("filter"); !reflect.DeepEqual(got, map[string]string{"status": ""}) {
				t.Errorf("PostFormMap = %v", got)
			}
			if value, ok := c.GetPostForm("empty"); value != "" || !ok {
				t.Errorf("empty form value = %q, present = %t", value, ok)
			}
			if _, ok := c.GetPostForm("absent"); ok {
				t.Error("missing form key reported present")
			}
		}
		return c.NoContent(http.StatusNoContent)
	})
	query := url.Values{"filter[owner]": {"alex", "sam"}, "filter[nested][key]": {"ignored"}, "empty": {""}}
	form := url.Values{"filter[status]": {""}, "empty": {""}}
	for _, body := range []string{"", form.Encode()} {
		req := httptest.NewRequest(http.MethodPost, "/?"+query.Encode(), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status %d, response %s", rec.Code, rec.Body)
		}
	}
}

func TestCustomBinderUsesCacheAndValidates(t *testing.T) {
	type input struct {
		Name string `validate:"required"`
	}
	decode := BodyBinderFunc(func(body []byte, dst any) error {
		if string(body) == "malformed" {
			return errors.New("private decoder details")
		}
		dst.(*input).Name = strings.TrimSpace(string(body))
		return nil
	})
	app := New(Config{BodyLimit: 12})
	app.POST("/", func(c *Context) error {
		var first, second input
		err1 := c.BindWith(&first, decode)
		err2 := c.BindWith(&second, decode)
		if !errors.Is(err1, err2) || first != second {
			t.Fatalf("repeat bind: %#v, %v and %#v, %v", first, err1, second, err2)
		}
		if err1 != nil {
			return err1
		}
		return c.OK(first.Name)
	})
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		{"too long to decode", 413, "PAYLOAD_TOO_LARGE"},
		{"valid", 200, "valid"},
		{" ", 400, `"field":"Name"`},
		{"", 400, "Request body is required"},
		{"malformed", 400, "Invalid request body"},
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)))
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) ||
			strings.Contains(rec.Body.String(), "private decoder details") {
			t.Errorf("body %q: status %d, response %s", tc.body, rec.Code, rec.Body)
		}
	}
}

func TestTypedCollectionValidationAndOpenAPI(t *testing.T) {
	type item struct {
		Email string `json:"email" validate:"required,email"`
	}
	type options struct {
		ID   string `uri:"id" validate:"uuid"`
		Page int    `query:"page,default=2" validate:"required"`
		Pair [2]int `query:"pair"`
	}
	app := New()
	app.GET("/{id}", Handle(func(context.Context, options) (Empty, error) { return Empty{}, nil }))
	app.POST("/", Handle(func(context.Context, []item) (Empty, error) { return Empty{}, nil }))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`[{"email":"bad"},{"email":""}]`))
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "[0].email") ||
		!strings.Contains(rec.Body.String(), "[1].email") {
		t.Fatalf("status %d, response %s", rec.Code, rec.Body)
	}
	err := DefaultValidator().Validate([2]*item{nil, {}})
	var validation *Error
	if !errors.As(err, &validation) || len(validation.Fields) != 1 || validation.Fields[0].Field != "[1].email" {
		t.Fatalf("array validation error = %#v", err)
	}
	spec, err := json.Marshal(app.OpenAPI(OpenAPIConfig{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"name":"id","required":true,"schema":{"format":"uuid","type":"string"}`,
		`"name":"page","schema":{"default":2,`,
		`"maxItems":2,"minItems":2,"type":"array"`,
		`"items":{"$ref":"#/components/schemas/item"},"type":"array"`,
	} {
		if !strings.Contains(string(spec), want) {
			t.Errorf("missing %s in OpenAPI document: %s", want, spec)
		}
	}
}
