package middleware

import (
	"log/slog"

	"github.com/ulims/opengo"
)

// ErrorLoggerConfig chooses the logger and recorded error types to report.
type ErrorLoggerConfig struct {
	Logger *slog.Logger     // default: app logger
	Types  opengo.ErrorType // zero includes all recorded types
}

// ErrorLogger logs selected entries from Context.RecordError after the
// handler chain returns. It passes any returned handler error to the caller.
func ErrorLogger(cfgs ...ErrorLoggerConfig) opengo.Middleware {
	var cfg ErrorLoggerConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			err := next(c)
			entries := c.RecordedErrors(cfg.Types)
			if len(entries) == 0 {
				return err
			}
			logger := cfg.Logger
			if logger == nil {
				logger = c.App().Logger()
			}
			for _, entry := range entries {
				logger.ErrorContext(c.Context(), "recorded request error",
					slog.String("method", c.Method()),
					slog.String("route", c.RoutePattern()),
					slog.String("request_id", c.RequestID()),
					slog.Uint64("error_type", uint64(entry.Type)),
					slog.Any("error", entry.Err),
					slog.Any("metadata", entry.Meta),
				)
			}
			return err
		}
	}
}
