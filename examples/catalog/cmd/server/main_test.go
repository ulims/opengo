package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const store = "3f2b1c9e-8d4a-4b6f-9e2d-1a2b3c4d5e6f"

func call(t *testing.T, srv *httptest.Server, method, path, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s: bad json %q", method, path, raw)
		}
	}
	if res.Header.Get("X-Request-Id") == "" {
		t.Errorf("%s %s: missing X-Request-Id", method, path)
	}
	return res.StatusCode, out
}

func TestCatalogEndToEnd(t *testing.T) {
	srv := httptest.NewServer(NewApp(slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	base := "/api/v1/stores/" + store + "/products"
	body := `{"name":"Jollof Rice","priceMinor":250000,"currency":"NGN"}`

	if code, _ := call(t, srv, "POST", base, "", body); code != 401 {
		t.Fatalf("anonymous create: %d", code)
	}
	if code, _ := call(t, srv, "POST", base, "customer-token", body); code != 403 {
		t.Fatalf("customer create: %d", code)
	}
	code, env := call(t, srv, "POST", base, "vendor-token", body)
	if code != 201 || env["message"] != "Product created" {
		t.Fatalf("create: %d %v", code, env)
	}
	id := env["data"].(map[string]any)["id"].(string)

	if code, env := call(t, srv, "POST", base, "vendor-token", body); code != 409 || env["errorCode"] != "CONFLICT" {
		t.Fatalf("duplicate: %d %v", code, env)
	}
	if code, env := call(t, srv, "POST", base, "vendor-token", `{"name":"x","currency":"EUR"}`); code != 400 || len(env["errors"].([]any)) != 3 {
		t.Fatalf("validation: %d %v", code, env)
	}

	if code, env := call(t, srv, "GET", base+"/"+id, "", ""); code != 200 || env["data"].(map[string]any)["name"] != "Jollof Rice" {
		t.Fatalf("get: %d %v", code, env)
	}
	code, env = call(t, srv, "GET", base+"?limit=10", "", "")
	if code != 200 || env["meta"].(map[string]any)["pagination"].(map[string]any)["totalCount"] != float64(1) {
		t.Fatalf("list: %d %v", code, env)
	}
	if code, _ := call(t, srv, "DELETE", base+"/"+id, "vendor-token", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, env := call(t, srv, "GET", base+"/"+id, "", ""); code != 404 || env["errorCode"] != "NOT_FOUND" {
		t.Fatalf("get deleted: %d %v", code, env)
	}
	if code, _ := call(t, srv, "GET", "/health/readiness", "", ""); code != 200 {
		t.Fatalf("readiness: %d", code)
	}
	code, doc := call(t, srv, "GET", "/openapi.json", "", "")
	paths, _ := doc["paths"].(map[string]any)
	if code != 200 || len(paths) != 2 || paths["/api/v1/stores/{storeID}/products/{productID}"] == nil {
		t.Fatalf("openapi: %d %v", code, paths)
	}
}
