package opengo

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func newShutdownTestApp(timeout time.Duration) *App {
	return New(Config{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Server: ServerConfig{ShutdownTimeout: timeout},
	})
}

func awaitShutdownTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server")
		var zero T
		return zero
	}
}

func TestServeShutdownOrdersRequestAndHooks(t *testing.T) {
	for _, tc := range []struct {
		name           string
		expire, hijack bool
	}{
		{name: "graceful"},
		{name: "deadline", expire: true},
		{name: "hijacked handler", expire: true, hijack: true},
	} {
		timeout := time.Second
		if tc.expire {
			timeout = 50 * time.Millisecond
		}
		t.Run(tc.name, func(t *testing.T) {
			app := newShutdownTestApp(timeout)
			entered := make(chan struct{})
			release := make(chan struct{})
			unblocked := false
			defer func() {
				if !unblocked {
					close(release)
				}
			}()
			finished := make(chan struct{})
			canceled := make(chan struct{})
			app.GET("/", func(c *Context) error {
				if tc.hijack {
					conn, _, err := c.Response().Hijack()
					if err != nil {
						return err
					}
					defer conn.Close()
				}
				close(entered)
				defer close(finished)
				select {
				case <-release:
					return c.NoContent(http.StatusNoContent)
				case <-c.Context().Done():
					close(canceled)
					<-release // Keep cleanup unsafe even after cancellation.
					return c.Context().Err()
				}
			})
			var hookRan atomic.Bool
			app.OnShutdown(func(context.Context) error {
				hookRan.Store(true)
				select {
				case <-finished:
					return nil
				default:
					return errors.New("cleanup overlapped the handler")
				}
			})

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- app.Serve(ctx, ln) }()
			client := &http.Client{Timeout: 4 * time.Second}
			defer client.CloseIdleConnections()
			request := make(chan error, 1)
			go func() {
				resp, err := client.Get("http://" + ln.Addr().String())
				if err == nil {
					resp.Body.Close()
					if resp.StatusCode != http.StatusNoContent {
						err = errors.New(resp.Status)
					}
				}
				request <- err
			}()
			awaitShutdownTest(t, entered)
			cancel()

			if tc.expire {
				if err := awaitShutdownTest(t, done); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Serve error = %v, want shutdown timeout", err)
				}
				awaitShutdownTest(t, canceled)
				if hookRan.Load() {
					t.Fatal("cleanup ran after an unsuccessful drain")
				}
				close(release)
				unblocked = true
				awaitShutdownTest(t, finished)
				if err := awaitShutdownTest(t, request); err == nil {
					t.Fatal("active connection survived forced shutdown")
				}
				return
			}

			close(release)
			unblocked = true
			if err := awaitShutdownTest(t, request); err != nil {
				t.Fatal(err)
			}
			if err := awaitShutdownTest(t, done); err != nil || !hookRan.Load() {
				t.Fatalf("Serve error = %v, cleanup ran = %t", err, hookRan.Load())
			}
			if !app.ShuttingDown() {
				t.Fatal("app became ready before a new serving lifecycle started")
			}
		})
	}
}

type shutdownProbeListener struct {
	net.Listener
	reading chan struct{}
}

func (l shutdownProbeListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &shutdownProbeConn{Conn: conn, reading: l.reading}, nil
}

type shutdownProbeConn struct {
	net.Conn
	reading chan struct{}
}

func (c *shutdownProbeConn) Read(p []byte) (int, error) {
	if c.reading != nil {
		close(c.reading)
		c.reading = nil
	}
	return c.Conn.Read(p)
}

func TestServeShutdownClosesConnectionWithoutFirstRequest(t *testing.T) {
	app := newShutdownTestApp(time.Second)
	var hookRan atomic.Bool
	app.OnShutdown(func(context.Context) error { hookRan.Store(true); return nil })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reading := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, shutdownProbeListener{Listener: ln, reading: reading}) }()
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	awaitShutdownTest(t, reading)
	cancel()
	if err := awaitShutdownTest(t, done); err != nil || !hookRan.Load() {
		t.Fatalf("Serve error = %v, cleanup ran = %t", err, hookRan.Load())
	}
}

func TestServeTransportWaitsForAllServeLoopsBeforeHooks(t *testing.T) {
	app := newShutdownTestApp(time.Second)
	var hookCalls int
	var lastLoopExited atomic.Bool
	app.OnShutdown(func(context.Context) error {
		hookCalls++
		if !lastLoopExited.Load() {
			return errors.New("cleanup ran before the last serve loop exited")
		}
		return nil
	})
	start := func(last bool) (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		started, stopped := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- app.ServeTransport(ctx, func() error {
				close(started)
				<-stopped
				if last {
					lastLoopExited.Store(true)
				}
				return http.ErrServerClosed
			}, func(context.Context) error {
				close(stopped)
				return nil
			})
		}()
		awaitShutdownTest(t, started)
		return cancel, done
	}
	cancelFirst, first := start(false)
	cancelLast, last := start(true)
	cancelFirst()
	if err := awaitShutdownTest(t, first); err != nil || hookCalls != 0 {
		t.Fatalf("first transport error = %v, cleanup calls = %d", err, hookCalls)
	}
	cancelLast()
	if err := awaitShutdownTest(t, last); err != nil || hookCalls != 1 {
		t.Fatalf("last transport error = %v, cleanup calls = %d", err, hookCalls)
	}
	err := app.ServeTransport(context.Background(), func() error {
		if app.ShuttingDown() {
			return errors.New("new lifecycle inherited stale shutdown state")
		}
		return http.ErrServerClosed
	}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}

func TestServeTransportStopsWaitingAtDeadline(t *testing.T) {
	app := newShutdownTestApp(30 * time.Millisecond)
	app.OnShutdown(func(context.Context) error {
		t.Error("cleanup ran before the serve loop exited")
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release := make(chan struct{})
	defer close(release)
	done := make(chan error, 1)
	go func() {
		done <- app.ServeTransport(ctx, func() error {
			<-release
			return http.ErrServerClosed
		}, func(context.Context) error { return nil })
	}()
	if err := awaitShutdownTest(t, done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ServeTransport error = %v, want shutdown timeout", err)
	}
	called := false
	if err := app.ServeTransport(context.Background(), func() error {
		called = true
		return http.ErrServerClosed
	}, func(context.Context) error { return nil }); err == nil || called {
		t.Fatalf("restart after incomplete shutdown: served = %t, error = %v", called, err)
	}
}
