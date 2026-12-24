package http3

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	quichttp3 "github.com/quic-go/quic-go/http3"
	"github.com/ulims/opengo"
)

func FuzzIntegration(f *testing.F) {
	serverTLS, clientTLS := testTLS(f)
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		f.Fatal(err)
	}
	url := "https://" + conn.LocalAddr().String()
	app := opengo.New(opengo.Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.POST("/", func(c *opengo.Context) error {
		payload, err := c.Body()
		if err != nil {
			return err
		}
		return c.Blob(http.StatusOK, "application/octet-stream", payload)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, app, conn, serverTLS) }()
	transport := &quichttp3.Transport{TLSClientConfig: clientTLS}
	f.Cleanup(func() {
		_ = transport.Close()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				f.Error(err)
			}
		case <-time.After(5 * time.Second):
			_ = conn.Close()
			f.Error("HTTP/3 fuzz server did not shut down")
		}
	})
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	f.Add([]byte{})
	f.Add([]byte{0, 1, 255})
	f.Fuzz(func(t *testing.T, payload []byte) {
		if len(payload) > 2048 {
			return
		}
		res, err := client.Post(url, "application/octet-stream", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		if err != nil || res.ProtoMajor != 3 || res.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
			t.Fatalf("echo: HTTP/%d status %d, got %d bytes, want %d, err %v", res.ProtoMajor, res.StatusCode, len(got), len(payload), err)
		}
	})
}
