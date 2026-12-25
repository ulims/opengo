package opengo

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ServerConfig tunes the http.Server built by Start/Serve. Zero values get
// production-safe defaults.
type ServerConfig struct {
	ReadHeaderTimeout time.Duration // default 10s (slowloris protection)
	ReadTimeout       time.Duration // default 30s
	WriteTimeout      time.Duration // default 0 (handlers use middleware.Timeout; WS/streams stay open)
	IdleTimeout       time.Duration // default 120s
	MaxHeaderBytes    int           // default 1 MiB
	ShutdownTimeout   time.Duration // drain and hook budget after DrainDelay, default 15s
	// DrainDelay keeps serving after a shutdown signal while readiness
	// reports 503, so load balancers stop routing first. Default 0.
	DrainDelay time.Duration
	// H2C enables HTTP/2 over cleartext (prior knowledge), for service mesh
	// / gRPC-gateway style east-west traffic. HTTP/1.1 keeps working.
	H2C bool
	// TLSCertFile / TLSKeyFile enable HTTPS (HTTP/2 negotiated via ALPN).
	TLSCertFile string
	TLSKeyFile  string
}

func (s ServerConfig) withDefaults() ServerConfig {
	if s.ReadHeaderTimeout == 0 {
		s.ReadHeaderTimeout = 10 * time.Second
	}
	if s.ReadTimeout == 0 {
		s.ReadTimeout = 30 * time.Second
	}
	if s.IdleTimeout == 0 {
		s.IdleTimeout = 120 * time.Second
	}
	if s.MaxHeaderBytes == 0 {
		s.MaxHeaderBytes = 1 << 20
	}
	if s.ShutdownTimeout == 0 {
		s.ShutdownTimeout = 15 * time.Second
	}
	return s
}

// OnShutdown registers a resource cleanup hook. Hooks run in reverse
// registration order after all active transports have drained and stopped.
// Hooks share the last transport's remaining budget and must honor their
// context. A failed drain skips cleanup hooks.
func (a *App) OnShutdown(fn func(ctx context.Context) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.shutdownHooks = append(a.shutdownHooks, fn)
}

// ShuttingDown reports whether shutdown has started for the current serving
// lifecycle. The flag stays set until a new lifecycle starts after a
// successful shutdown.
func (a *App) ShuttingDown() bool { return a.shuttingDown.Load() }

// Start listens on addr and blocks until SIGINT/SIGTERM, then shuts down
// gracefully. It is the typical cmd/server/main.go entry point.
func (a *App) Start(addr string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.StartContext(ctx, addr)
}

// StartTLS is Start over HTTPS.
func (a *App) StartTLS(addr, certFile, keyFile string) error {
	a.config.Server.TLSCertFile, a.config.Server.TLSKeyFile = certFile, keyFile
	return a.Start(addr)
}

// StartContext listens on addr ("host:port", or "unix:/path/to.sock") and
// serves until ctx is cancelled.
func (a *App) StartContext(ctx context.Context, addr string) error {
	network := "tcp"
	if p, ok := strings.CutPrefix(addr, "unix:"); ok {
		network, addr = "unix", p
	}
	ln, err := net.Listen(network, addr)
	if err != nil {
		return err
	}
	return a.Serve(ctx, ln)
}

// StartFD serves on an inherited listening file descriptor until ctx is
// cancelled. It takes ownership of fd and closes the original descriptor
// after duplicating it into a net.Listener.
func (a *App) StartFD(ctx context.Context, fd uintptr) error {
	file := os.NewFile(fd, "opengo listener")
	if file == nil {
		return errors.New("opengo: invalid listener file descriptor")
	}
	ln, err := net.FileListener(file)
	closeErr := file.Close()
	if err != nil {
		return errors.Join(err, closeErr)
	}
	if closeErr != nil {
		return errors.Join(closeErr, ln.Close())
	}
	return a.Serve(ctx, ln)
}

// ServerSettings returns the effective server settings, including defaults.
func (a *App) ServerSettings() ServerConfig { return a.config.Server.withDefaults() }

// Serve serves on ln until ctx is cancelled, then drains and runs hooks.
func (a *App) Serve(ctx context.Context, ln net.Listener) error {
	if err := a.beginTransport(); err != nil {
		return errors.Join(err, ln.Close())
	}
	cfg := a.ServerSettings()
	requestCtx, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	drain := &httpDrain{handler: a, done: make(chan struct{})}
	srv := &http.Server{
		Handler:           drain,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(a.logger.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return requestCtx },
	}
	if cfg.H2C {
		var p http.Protocols
		p.SetHTTP1(true)
		p.SetHTTP2(true)
		p.SetUnencryptedHTTP2(true)
		srv.Protocols = &p
	}
	tls := cfg.TLSCertFile != "" || cfg.TLSKeyFile != ""
	var pending httpPendingConnections
	if !tls && !cfg.H2C {
		srv.ConnState = pending.update
	}

	return a.serveTransport(ctx, func() error {
		a.logger.Info("http server listening",
			slog.String("service", a.config.Name),
			slog.String("addr", ln.Addr().String()),
			slog.Bool("tls", tls),
			slog.Bool("h2c", cfg.H2C),
			slog.Int("routes", len(a.routes)),
			slog.String("version", a.config.Version))
		if tls {
			return srv.ServeTLS(ln, cfg.TLSCertFile, cfg.TLSKeyFile)
		}
		return srv.Serve(ln)
	}, func(sctx context.Context) error {
		drain.stop()
		pending.close()
		err := srv.Shutdown(sctx)
		if err == nil {
			// net/http stops tracking a connection once it is hijacked.
			// Include any handler still running on such a connection.
			select {
			case <-drain.done:
				return nil
			case <-sctx.Done():
				err = sctx.Err()
			}
		}
		cancelRequests()
		return errors.Join(err, srv.Close())
	})
}

// httpPendingConnections tracks plain HTTP/1 connections that have yet to
// send a request. net/http allows StateNew connections several seconds
// during shutdown, which can outlast a short application drain budget.
type httpPendingConnections struct {
	mu      sync.Mutex
	pending map[net.Conn]struct{}
	closed  bool
}

func (p *httpPendingConnections) update(conn net.Conn, state http.ConnState) {
	// Serve also accepts caller-provided listeners. Leave TLS connections and
	// connections without a comparable identity to net/http.
	if _, secure := conn.(interface{ ConnectionState() tls.ConnectionState }); secure || !reflect.ValueOf(conn).Comparable() {
		return
	}
	p.mu.Lock()
	if state != http.StateNew {
		delete(p.pending, conn)
		p.mu.Unlock()
		return
	}
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		return
	}
	if p.pending == nil {
		p.pending = make(map[net.Conn]struct{})
	}
	p.pending[conn] = struct{}{}
	p.mu.Unlock()
}

func (p *httpPendingConnections) close() {
	p.mu.Lock()
	p.closed = true
	pending := p.pending
	p.pending = nil
	p.mu.Unlock()
	for conn := range pending {
		_ = conn.Close()
	}
}

type httpDrain struct {
	handler http.Handler
	mu      sync.Mutex
	active  int
	stopped bool
	done    chan struct{}
}

func (d *httpDrain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	d.active++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.active--
		if d.stopped && d.active == 0 {
			close(d.done)
		}
	}()
	d.handler.ServeHTTP(w, r)
}

func (d *httpDrain) stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped = true
	if d.active == 0 {
		close(d.done)
	}
}

// ServeTransport runs an app's server lifecycle for an alternate HTTP
// transport. serve blocks while the transport is running. shutdown must
// stop admissions, drain admitted requests within its context budget, and
// cause serve to return. Returning nil certifies that requests have drained.
// On cancellation, readiness, DrainDelay and OnShutdown behave as in Serve.
// After an incomplete drain, use a new App for a new serving lifecycle.
func (a *App) ServeTransport(ctx context.Context, serve func() error, shutdown func(context.Context) error) error {
	if err := a.beginTransport(); err != nil {
		return err
	}
	return a.serveTransport(ctx, serve, shutdown)
}

func (a *App) beginTransport() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runningHooks || a.activeTransports != 0 && a.shuttingDown.Load() {
		return errors.New("opengo: cannot start a transport during shutdown")
	}
	if a.shuttingDown.Load() && a.drainFailed {
		return errors.New("opengo: cannot restart an app after an incomplete shutdown")
	}
	if a.activeTransports == 0 {
		a.shuttingDown.Store(false)
		a.drainFailed = false
	}
	a.activeTransports++
	return nil
}

func (a *App) serveTransport(ctx context.Context, serve func() error, shutdown func(context.Context) error) (err error) {
	cfg := a.ServerSettings()
	errCh := make(chan error, 1)
	go func() { errCh <- serve() }()

	select {
	case err := <-errCh:
		a.endTransport(ctx, false)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	a.mu.Lock()
	a.shuttingDown.Store(true)
	a.mu.Unlock()
	a.logger.Info("shutdown started", slog.String("service", a.config.Name))
	if cfg.DrainDelay > 0 {
		time.Sleep(cfg.DrainDelay)
	}

	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	drained := false
	defer func() {
		if hookErr := a.endTransport(sctx, drained); hookErr != nil {
			err = errors.Join(err, hookErr)
		}
	}()

	shutdownErr := shutdown(sctx)
	select {
	case serveErr := <-errCh:
		drained = shutdownErr == nil
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		return errors.Join(shutdownErr, serveErr)
	case <-sctx.Done():
		if errors.Is(shutdownErr, sctx.Err()) {
			return shutdownErr
		}
		return errors.Join(shutdownErr, sctx.Err())
	}
}

func (a *App) endTransport(ctx context.Context, drained bool) error {
	a.mu.Lock()
	a.activeTransports--
	a.drainFailed = a.drainFailed || !drained
	if a.activeTransports != 0 || a.drainFailed {
		a.mu.Unlock()
		return nil
	}
	a.runningHooks = true
	hooks := append([]func(context.Context) error(nil), a.shutdownHooks...)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.runningHooks = false
		a.mu.Unlock()
	}()

	var errs []error
	for i := len(hooks) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := hooks[i](ctx); err != nil {
			errs = append(errs, err)
		}
	}
	a.logger.Info("shutdown complete", slog.String("service", a.config.Name))
	return errors.Join(errs...)
}
