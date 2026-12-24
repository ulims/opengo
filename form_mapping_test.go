package opengo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestMapFormWithTagBindsNestedFieldsAndMaps(t *testing.T) {
	type child struct {
		Name  string
		Count int `input:"cnt,default=3"`
	}
	type Embedded struct {
		Pinned bool `input:"pin"`
	}
	type input struct {
		*Embedded
		Nested *child
		Absent *struct{ Email string }
		Hidden *struct{ Secret string } `input:"-"`
		Config map[string]int           `input:"config"`
	}
	values := url.Values{
		"Name": {"tagless"}, "pin": {"true"}, "Secret": {"ignored"},
		"config": {`{"size":2}`},
		"repeat": {"first", "last"}, "empty": nil,
	}
	var dst *input
	if err := MapFormWithTag(&dst, values, "input"); err != nil {
		t.Fatal(err)
	}
	if dst == nil || dst.Nested == nil || *dst.Nested != (child{Name: "tagless", Count: 3}) ||
		dst.Embedded == nil || !dst.Pinned || dst.Absent != nil || dst.Hidden != nil || dst.Config["size"] != 2 {
		t.Fatalf("mapped struct = %+v", dst)
	}
	type stringMap map[string]string
	var last stringMap
	all := map[string][]string{"keep": {"existing"}}
	if err := MapFormWithTag(&last, values, "input"); err != nil {
		t.Fatal(err)
	}
	if err := MapFormWithTag(all, values, ""); err != nil {
		t.Fatal(err)
	}
	values["repeat"][0] = "changed"
	if last["repeat"] != "last" || !reflect.DeepEqual(all["repeat"], []string{"first", "last"}) || all["keep"][0] != "existing" {
		t.Fatalf("mapped values = %v, %v", last, all)
	}
	if _, ok := last["empty"]; ok {
		t.Errorf("value-less key was assigned in %v", last)
	}
	if err := MapFormWithTag(&map[string]int{}, values, "form"); err == nil {
		t.Fatal("unsupported map accepted")
	}
}

func TestMapFormWithTagDoesNotAllocateRecursiveFields(t *testing.T) {
	type node struct {
		Name string
		Next *node
	}
	var dst node
	if err := MapFormWithTag(&dst, url.Values{"Name": {"head"}}, ""); err != nil {
		t.Fatal(err)
	}
	if dst.Name != "head" || dst.Next != nil {
		t.Fatalf("mapped recursive struct = %+v", dst)
	}
}

type parsedParam int

func (p *parsedParam) UnmarshalParam(s string) error {
	n, err := strconv.Atoi(s)
	if err == nil {
		*p = parsedParam(n + 100)
	}
	return err
}

type dualParam parsedParam

func (p *dualParam) UnmarshalParam(s string) error {
	return (*parsedParam)(p).UnmarshalParam(s)
}

func (p *dualParam) UnmarshalText(s []byte) error {
	n, err := strconv.Atoi(string(s))
	if err == nil {
		*p = dualParam(n + 200)
	}
	return err
}

type parsedList []string

func (p *parsedList) UnmarshalParam(s string) error {
	*p = strings.Split(s, "|")
	return nil
}

func TestParameterParserSelection(t *testing.T) {
	type parsers struct {
		Only     *parsedParam  `form:"only,parser=encoding.TextUnmarshaler" query:"only,parser=encoding.TextUnmarshaler"`
		Both     dualParam     `form:"both" query:"both"`
		Text     dualParam     `form:"text,parser=encoding.TextUnmarshaler" query:"text,parser=encoding.TextUnmarshaler"`
		Default  parsedParam   `form:"default,default=3" query:"default,default=3"`
		Elements []parsedParam `form:"elements" query:"elements" collection_format:"csv"`
		Whole    parsedList    `form:"whole" query:"whole" collection_format:"csv"`
	}
	values := url.Values{
		"only": {"1"}, "both": {"2"}, "text": {"4"}, "elements": {"5,6"},
		"whole": {"a,b|c"},
	}
	var mapped, legacy parsers
	if err := MapFormWithTag(&mapped, values, "form"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/?"+values.Encode(), nil)
	c := New().NewHandlerContext(httptest.NewRecorder(), req)
	if err := c.BindQuery(&legacy); err != nil {
		t.Fatal(err)
	}
	if mapped.Both != 102 || legacy.Both != 202 {
		t.Errorf("default parser selection = advanced %v, legacy %v", mapped.Both, legacy.Both)
	}
	for _, got := range []parsers{mapped, legacy} {
		if got.Only == nil || *got.Only != 101 || got.Text != 204 || got.Default != 103 ||
			!reflect.DeepEqual(got.Elements, []parsedParam{105, 106}) ||
			!reflect.DeepEqual(got.Whole, parsedList{"a,b", "c"}) {
			t.Errorf("parser output = %+v", got)
		}
	}
	app := New()
	type input struct {
		Token parsedParam `param:"tok"`
		Stamp dualParam   `header:"X-Stamp,parser=encoding.TextUnmarshaler"`
	}
	app.GET("/{tok}", Handle(func(_ context.Context, in input) (input, error) {
		return in, nil
	}))
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/7", nil)
	r.Header.Set("X-Stamp", "9")
	app.ServeHTTP(rec, r)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Token":107,"Stamp":209`) {
		t.Fatalf("URI + header parsers: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/invalid", nil))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"field":"tok"`) {
		t.Errorf("invalid parameter: %d %s", rec.Code, rec.Body)
	}
	spec, err := json.Marshal(app.OpenAPI(OpenAPIConfig{}))
	if err != nil || !strings.Contains(string(spec), `"name":"tok","required":true,"schema":{"type":"string"}`) ||
		!strings.Contains(string(spec), `"name":"X-Stamp","schema":{"type":"string"}`) {
		t.Errorf("parser parameter schema = %s (%v)", spec, err)
	}
}

func TestAdvancedFormMappingThroughHandlers(t *testing.T) {
	type input struct {
		ID    string `param:"id"`
		Name  string
		Term  string `form:"term" validate:"required"`
		Query string `query:"explicit" form:"fallback"`
		Child *struct {
			Count int `form:"count"`
		}
	}
	for _, advanced := range []bool{false, true} {
		app := New(Config{AdvancedFormMapping: advanced})
		h := Handle(func(_ context.Context, in input) (input, error) { return in, nil })
		app.GET("/{id}", h)
		app.POST("/{id}", h)
		get := httptest.NewRequest("GET", "/real?ID=wrong&Name=query&term=hello&explicit=yes&fallback=no&count=3", nil)
		post := httptest.NewRequest("POST", "/real?term=query&explicit=header-independent", strings.NewReader("ID=wrong&Name=body&term=hello&count=4"))
		post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, r := range []*http.Request{get, post} {
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, r)
			if r.Method == "GET" && !advanced {
				if rec.Code != 400 {
					t.Errorf("legacy GET bound a form-tagged parameter: %d %s", rec.Code, rec.Body)
				}
				continue
			}
			var response struct{ Data input }
			if err := json.Unmarshal(rec.Body.Bytes(), &response); rec.Code >= 300 || err != nil {
				t.Fatalf("advanced=%v %s: %d %s (%v)", advanced, r.Method, rec.Code, rec.Body, err)
			}
			data := response.Data
			if data.ID != "real" || data.Term != "hello" {
				t.Fatalf("path/body precedence: %+v", data)
			}
			if !advanced && (data.Name != "" || data.Child != nil) {
				t.Fatalf("legacy binding changed: %+v", data)
			}
			switch {
			case advanced && r.Method == "GET":
				if data.Name != "query" || data.Query != "yes" || data.Child == nil || data.Child.Count != 3 {
					t.Fatalf("advanced query result = %+v", data)
				}
			case advanced && r.Method == "POST":
				if data.Name != "body" || data.Child == nil || data.Child.Count != 4 {
					t.Fatalf("advanced form result = %+v", data)
				}
			}
		}
	}
}

func TestBindFormMultipartAndBodyLimit(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, name := range []string{"a.txt", "b.txt"} {
		part, err := writer.CreateFormFile("uploads", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	c := New().NewHandlerContext(httptest.NewRecorder(), req)
	var input struct {
		Files *struct {
			Headers [2]multipart.FileHeader `form:"uploads"`
		}
	}
	if err := c.BindForm(&input); err != nil {
		t.Fatal(err)
	}
	if input.Files == nil || input.Files.Headers[0].Filename != "a.txt" || input.Files.Headers[1].Filename != "b.txt" {
		t.Fatalf("multipart input = %+v", input)
	}
	req = httptest.NewRequest("POST", "/", strings.NewReader("name=too-long"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c = New(Config{BodyLimit: 5}).NewHandlerContext(httptest.NewRecorder(), req)
	for range 2 {
		if err := c.BindForm(&input); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("BindForm = %v, want ErrPayloadTooLarge", err)
		}
	}
}
