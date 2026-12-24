package http3

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	quichttp3 "github.com/quic-go/quic-go/http3"
	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
)

func TestServeHTTP3AndDrain(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	baseURL := "https://" + conn.LocalAddr().String()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := opengo.New(opengo.Config{Logger: logger, Server: opengo.ServerConfig{
		DrainDelay: 300 * time.Millisecond, ShutdownTimeout: 4 * time.Second,
	}})
	app.Health(nil)
	type key struct{}
	app.GET("/hello", func(c *opengo.Context) error {
		value, _ := c.Context().Value(key{}).(string)
		return c.String(200, value)
	})
	app.POST("/limited", opengo.WrapFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err == nil {
			_, _ = io.WriteString(w, opengo.ClientIPFrom(r.Context()))
		}
	}), middleware.ClientIP("127.0.0.1"), middleware.BodyLimit(4))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	app.GET("/hold", func(c *opengo.Context) error {
		close(entered)
		select {
		case <-release:
			return c.String(200, "finished")
		case <-c.Context().Done():
			return c.Context().Err()
		}
	})
	var hooks []string
	app.OnShutdown(func(context.Context) error { hooks = append(hooks, "first"); return nil })
	app.OnShutdown(func(context.Context) error { hooks = append(hooks, "second"); return nil })
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "hello"))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, app, conn, serverTLS) }()
	transport := &quichttp3.Transport{TLSClientConfig: clientTLS}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	response, err := client.Get(baseURL + "/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || response.ProtoMajor != 3 || string(body) != "hello" || readErr != nil {
		t.Fatalf("hello: protocol %s, status %d, body %q, error %v", response.Proto, response.StatusCode, body, readErr)
	}
	for _, tc := range []struct {
		body     string
		streamed bool
		status   int
	}{{"four", true, 200}, {"extra", false, 413}, {"extra", true, 413}} {
		var body io.Reader = strings.NewReader(tc.body)
		if tc.streamed {
			body = io.NopCloser(body)
		}
		req, err := http.NewRequest(http.MethodPost, baseURL+"/limited", body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tc.status || res.ProtoMajor != 3 ||
			tc.status == 200 && string(data) != "203.0.113.7" || tc.status == 413 && !strings.Contains(string(data), opengo.CodePayloadTooLarge) {
			t.Fatalf("limited streamed=%t response %s %d %q, err %v", tc.streamed, res.Proto, res.StatusCode, data, err)
		}
	}

	type result struct {
		status int
		body   string
		err    error
	}
	held := make(chan result, 1)
	go func() {
		res, err := client.Get(baseURL + "/hold")
		if err != nil {
			held <- result{err: err}
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		held <- result{status: res.StatusCode, body: string(b), err: err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the handler")
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for !app.ShuttingDown() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ready, err := client.Get(baseURL + "/health/readiness")
	if err != nil {
		t.Fatal(err)
	}
	ready.Body.Close()
	if ready.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("readiness during drain: %d", ready.StatusCode)
	}
	select {
	case got := <-held:
		t.Fatalf("active request ended before release: %+v", got)
	case <-time.After(app.ServerSettings().DrainDelay + 40*time.Millisecond):
	}
	once.Do(func() { close(release) })
	select {
	case got := <-held:
		if got.err != nil || got.status != 200 || got.body != "finished" {
			t.Errorf("active request after cancellation: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("active request did not return")
	}
	select {
	case err := <-done:
		if err != nil || len(hooks) != 2 || hooks[0] != "second" || hooks[1] != "first" {
			t.Errorf("shutdown error = %v, hooks = %v", err, hooks)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP/3 shutdown did not finish")
	}
}

func testTLS(t testing.TB) (*tls.Config, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		&tls.Config{RootCAs: roots}
}
