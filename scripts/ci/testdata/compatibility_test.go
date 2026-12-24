package installcheck

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ulims/opengo"
)

func TestConsumerHTTPContract(t *testing.T) {
	type record struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	app := opengo.New()
	app.UseHTTP(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Consumer", "active")
			next.ServeHTTP(w, r)
		})
	})
	app.POST("/records/{id}", func(c *opengo.Context) error {
		var data record
		if err := c.BindBody(&data); err != nil {
			return err
		}
		data.ID = c.Param("id")
		return c.Success(http.StatusCreated, "saved", data)
	})
	for _, tc := range []struct {
		path, body string
		status     int
		code       string
	}{
		{"/records/42", `{"name":"opal"}`, http.StatusCreated, ""},
		{"/records/42", `{"name":42}`, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"/missing", `{}`, http.StatusNotFound, "ROUTE_NOT_FOUND"},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		app.ServeHTTP(res, req)
		var envelope struct {
			Success    bool   `json:"success"`
			StatusCode int    `json:"statusCode"`
			ErrorCode  string `json:"errorCode"`
			Path       string `json:"path"`
			Method     string `json:"method"`
			Data       record `json:"data"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if res.Code != tc.status || envelope.StatusCode != tc.status || envelope.Success != (tc.code == "") ||
			envelope.ErrorCode != tc.code || envelope.Path != tc.path || envelope.Method != http.MethodPost ||
			res.Header().Get("X-Consumer") != "active" || !strings.HasPrefix(res.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s response = %d %v %s", tc.path, res.Code, res.Header(), res.Body.String())
		}
		if tc.code == "" && envelope.Data != (record{ID: "42", Name: "opal"}) {
			t.Fatalf("bound response data = %+v", envelope.Data)
		}
	}
}

func TestConsumerShutdown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	app := opengo.New()
	entered, release, hook := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	app.GET("/hold", func(c *opengo.Context) error {
		close(entered)
		<-release
		return c.String(http.StatusOK, "finished")
	})
	app.OnShutdown(func(context.Context) error { close(hook); return nil })
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, listener) }()
	defer func() {
		cancel()
		unblock()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	}()
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	type response struct {
		status int
		body   string
		err    error
	}
	read := make(chan response, 1)
	go func() {
		res, err := client.Get("http://" + listener.Addr().String() + "/hold")
		if err != nil {
			read <- response{err: err}
			return
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		read <- response{res.StatusCode, string(body), err}
	}()
	select {
	case <-entered:
	case got := <-read:
		t.Fatalf("request ended before reaching handler: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach handler")
	}
	cancel()
	unblock()
	if got := <-read; got.err != nil || got.status != http.StatusOK || got.body != "finished" {
		t.Fatalf("request during shutdown: %+v", got)
	}
	select {
	case <-hook:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown hook did not run")
	}
}
