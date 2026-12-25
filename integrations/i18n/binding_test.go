package i18n

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ulims/opengo"
)

func TestBoundFieldAndDefaultRoutes(t *testing.T) {
	cat := must(t, config())
	app := opengo.New(opengo.Config{Renderer: Renderer(nil)})
	app.Use(cat.Middleware())
	app.POST("/", func(c *opengo.Context) error {
		var input struct {
			Email string `json:"email" validate:"required"`
		}
		if err := c.Bind(&input); err != nil {
			return err
		}
		return c.OK(input)
	})
	req := httptest.NewRequest("POST", "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "fr")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	var resp opengo.APIResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || resp.Message != "Invalide" || len(resp.Errors) != 1 || resp.Errors[0].Message != "Adresse obligatoire" {
		t.Fatalf("unexpected response %s", w.Body)
	}
	req = httptest.NewRequest("GET", "/missing", nil)
	req.Header.Set("Accept-Language", "fr")
	w = httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != 404 || !strings.Contains(w.Body.String(), "Introuvable") {
		t.Fatal(w.Body)
	}
}
