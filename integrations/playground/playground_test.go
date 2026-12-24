package playground

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/ulims/opengo"
)

func TestGinTagsAndStructRulesThroughTypedHandler(t *testing.T) {
	type input struct {
		Email   string   `json:"email" binding:"required,email"`
		Confirm string   `json:"confirm" binding:"eqfield=Email"`
		Tags    []string `json:"tags" binding:"dive,alpha"`
	}
	v := New("binding")
	v.Engine().RegisterStructValidation(func(level validator.StructLevel) {
		if current := level.Current().Interface().(input); len(current.Tags) == 0 {
			level.ReportError(current.Tags, "tags", "Tags", "catalog_tag", "")
		}
	}, input{})
	app := opengo.New(opengo.Config{Validator: v})
	app.POST("/", opengo.Handle(func(context.Context, []input) (opengo.Empty, error) {
		return opengo.Empty{}, nil
	}))

	for _, tc := range []struct {
		body string
		code int
		want map[string]string
	}{
		{
			body: `[{"email":"a@example.com","confirm":"wrong","tags":["bad#"]},{"email":"","confirm":""}]`,
			code: http.StatusBadRequest,
			want: map[string]string{"[0].confirm": "eqfield", "[0].tags[0]": "alpha", "[1].email": "required", "[1].tags": "catalog_tag"},
		},
		{
			body: `[{"email":"a@example.com","confirm":"a@example.com","tags":["good"]}]`,
			code: http.StatusCreated,
		},
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)))
		if rec.Code != tc.code {
			t.Fatalf("status %d, want %d: %s", rec.Code, tc.code, rec.Body)
		}
		if tc.want == nil {
			continue
		}
		var response opengo.APIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		got := make(map[string]string)
		for _, field := range response.Errors {
			got[field.Field] = field.Code
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("fields = %v, want %v", got, tc.want)
		}
	}
}
