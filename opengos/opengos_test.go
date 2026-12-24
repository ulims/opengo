package opengos

import (
	"net/http/httptest"
	"testing"
)

func TestAppIsShared(t *testing.T) {
	app := App()
	if app == nil || app != App() {
		t.Fatal("App did not return one shared app")
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/missing", nil))
	if rec.Code != 404 {
		t.Fatalf("unmatched route = %d", rec.Code)
	}
}
