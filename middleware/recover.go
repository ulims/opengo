package middleware

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/ulims/opengo"
)

// RecoverConfig configures Recover.
type RecoverConfig struct {
	// OnPanic is called with the recovered value (e.g. sentry.RecoverPanic).
	OnPanic func(c *opengo.Context, recovered any, stack []byte)
	// DisableStack skips stack capture in logs.
	DisableStack bool
}

// RecoveryHandler handles a recovered panic. Return an error to use the app's
// error renderer, or write the response and return nil.
type RecoveryHandler func(c *opengo.Context, recovered any) error

// Recover turns panics into a 500 envelope ("Unexpected server error") and
// logs them. http.ErrAbortHandler is re-panicked, as net/http expects.
func Recover(cfgs ...RecoverConfig) opengo.Middleware {
	var cfg RecoverConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	return recoverWith(cfg, nil, recoveryLogger)
}

// CustomRecovery recovers panics and lets handler choose the response.
// A nil handler uses the standard 500 envelope.
func CustomRecovery(handler RecoveryHandler) opengo.Middleware {
	return recoverWith(RecoverConfig{}, handler, recoveryLogger)
}

// CustomRecoveryWithWriter sends panic diagnostics to out. A nil writer
// suppresses this middleware's diagnostic record. A nil handler uses the
// standard 500 envelope.
func CustomRecoveryWithWriter(out io.Writer, handler RecoveryHandler) opengo.Middleware {
	var logger *slog.Logger
	if out != nil {
		logger = slog.New(slog.NewTextHandler(out, nil))
	}
	return recoverWith(RecoverConfig{}, handler, func(*opengo.Context) *slog.Logger { return logger })
}

func recoveryLogger(c *opengo.Context) *slog.Logger { return c.App().Logger() }

func recoverWith(cfg RecoverConfig, handler RecoveryHandler, loggerFor func(*opengo.Context) *slog.Logger) opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) (err error) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if e, ok := rec.(error); ok && errors.Is(e, http.ErrAbortHandler) {
					panic(rec)
				}
				logger := loggerFor(c)
				var stack []byte
				if !cfg.DisableStack && (logger != nil || cfg.OnPanic != nil) {
					stack = debug.Stack()
				}
				if logger != nil {
					logger.ErrorContext(c.Context(), "panic recovered",
						slog.String("method", c.Method()),
						slog.String("path", c.Path()),
						slog.String("route", c.RoutePattern()),
						slog.String("request_id", c.RequestID()),
						slog.String("panic", fmt.Sprint(rec)),
						slog.String("stack", string(stack)),
					)
				}
				if cfg.OnPanic != nil {
					cfg.OnPanic(c, rec, stack)
				}
				if handler != nil {
					err = handler(c, rec)
					return
				}
				err = opengo.Internal("Unexpected server error").WithInternal(fmt.Errorf("panic: %v", rec))
			}()
			return next(c)
		}
	}
}
