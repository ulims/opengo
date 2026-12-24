package opengo_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ulims/opengo"
)

func TestWrappedHandlerSeesPathValues(t *testing.T) {
	app := opengo.New()
	var got, viaURLParam string
	app.HandleFunc("PUT /upload/put/{publicId}", func(w http.ResponseWriter, r *http.Request) {
		got = r.PathValue("publicId")
		viaURLParam = opengo.URLParam(r, "publicId")
		w.WriteHeader(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/upload/put/abc-123", nil))
	if rec.Code != http.StatusNoContent || got != "abc-123" || viaURLParam != "abc-123" {
		t.Fatalf("code=%d PathValue=%q URLParam=%q", rec.Code, got, viaURLParam)
	}
}
