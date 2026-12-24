package jsoniter

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
)

func TestConfiguredJSONCodec(t *testing.T) {
	app := opengo.New(opengo.Config{JSON: Codec{}, JSONUseNumber: true})
	app.POST("/", func(c *opengo.Context) error {
		var value struct {
			Count any `json:"count"`
		}
		if err := c.BindBody(&value); err != nil {
			return err
		}
		if value.Count != json.Number("9007199254740993") {
			t.Errorf("decoded count = %T %v", value.Count, value.Count)
		}
		return c.JSON(200, value)
	})
	for _, test := range []struct {
		body   string
		status int
		want   string
	}{
		{`{"count":9007199254740993}`, 200, `{"count":9007199254740993}`},
		{`{"count":1,"unknown":false}`, 400, "VALIDATION_FAILED"},
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest("POST", "/", strings.NewReader(test.body)))
		if rec.Code != test.status || !strings.Contains(rec.Body.String(), test.want) {
			t.Errorf("%s: status %d, body %q", test.body, rec.Code, rec.Body.String())
		}
	}
}
