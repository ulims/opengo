package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOrders(t *testing.T) {
	app := router()
	for _, tc := range []struct {
		body   string
		status int
		parts  []string
	}{
		{`{"name":"Ada","items":["a","b"]}`, 201, []string{"Commande créée", "Bonjour, Ada", "2 articles"}},
		{`{}`, 400, []string{"Vérifiez votre commande", "Le champ name est obligatoire", "VALIDATION_FAILED"}},
	} {
		r := httptest.NewRequest("POST", "/orders", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept-Language", "fr-CA")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		for _, part := range tc.parts {
			if w.Code != tc.status || !strings.Contains(w.Body.String(), part) {
				t.Fatal(w.Body)
			}
		}
	}
}
