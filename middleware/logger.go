package middleware

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ulims/opengo"
)

// LoggerConfig configures Logger.
type LoggerConfig struct {
	Logger *slog.Logger // default: app logger
	// Skip excludes requests (health probes, /metrics) from access logs.
	Skip func(c *opengo.Context) bool
	// SkipPaths excludes exact request paths from access logs.
	SkipPaths []string
	// IncludeQuery logs the raw query string in a separate attribute.
	// Enable it only when the query is suitable for logging.
	IncludeQuery bool
	// Fields adds custom attributes (e.g. actor id from the principal).
	Fields func(c *opengo.Context) []slog.Attr
	// Output selects a console writer in place of structured access logs.
	// Formatter or Color also selects console output, using stdout when
	// Output is nil.
	Output io.Writer
	// Formatter customizes one console log entry. It may run concurrently
	// and must not retain LogEntry.Context after it returns.
	Formatter func(LogEntry) string
	// Color adds ANSI status colors to the default console format.
	Color bool
}

// LogEntry describes a completed request for a console access-log formatter.
type LogEntry struct {
	Context *opengo.Context
	Time    time.Time
	Level   slog.Level
	Status  int
	Bytes   int64
	Elapsed time.Duration
	Query   string
	Fields  []slog.Attr
	Color   bool
}

// SkipInfra excludes /health*, /metrics and /internal/* from access logs.
func SkipInfra(c *opengo.Context) bool {
	p := c.Path()
	return p == "/metrics" || hasPrefix(p, "/health") || hasPrefix(p, "/internal/")
}

// Logger writes one structured access log per request. It renders handler
// errors itself (c.Error) so it can log the final status; place it after
// RequestID and before Recover.
func Logger(cfgs ...LoggerConfig) opengo.Middleware {
	var cfg LoggerConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	skipPaths := make(map[string]struct{}, len(cfg.SkipPaths))
	for _, path := range cfg.SkipPaths {
		skipPaths[path] = struct{}{}
	}
	output, format := cfg.Output, cfg.Formatter
	if output == nil && (format != nil || cfg.Color) {
		output = os.Stdout
	}
	if format == nil {
		format = formatConsoleEntry
	}
	var outputMu sync.Mutex
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if _, skip := skipPaths[c.Path()]; skip || cfg.Skip != nil && cfg.Skip(c) {
				return next(c)
			}
			start := time.Now()
			if err := next(c); err != nil {
				c.Error(err)
			}
			logger := cfg.Logger
			if logger == nil {
				logger = c.App().Logger()
			}
			status := c.Response().Status()
			if status == 0 {
				status = 200
			}
			level := slog.LevelInfo
			switch {
			case status >= 500:
				level = slog.LevelError
			case status >= 400:
				level = slog.LevelWarn
			}
			if output != nil {
				now := time.Now()
				entry := LogEntry{Context: c, Time: now, Level: level, Status: status,
					Bytes: c.Response().Size(), Elapsed: now.Sub(start), Color: cfg.Color}
				if cfg.IncludeQuery {
					entry.Query = c.Request().URL.RawQuery
				}
				if cfg.Fields != nil {
					entry.Fields = cfg.Fields(c)
				}
				line := format(entry)
				outputMu.Lock()
				_, err := io.WriteString(output, line)
				outputMu.Unlock()
				if err != nil {
					logger.ErrorContext(c.Context(), "access log write failed", slog.Any("error", err))
				}
				return nil
			}
			id := c.Identity()
			attrs := []slog.Attr{
				slog.String("method", c.Method()),
				slog.String("path", c.Path()),
				slog.String("route", c.RoutePattern()),
				slog.Int("status", status),
				slog.Int64("bytes", c.Response().Size()),
				slog.Duration("duration", time.Since(start)),
				slog.String("client_ip", c.RealIP()),
				slog.String("request_id", id.RequestID),
				slog.String("correlation_id", id.CorrelationID),
			}
			if err := c.Err(); err != nil {
				attrs = append(attrs, slog.String("error", err.Error()))
			}
			if cfg.IncludeQuery {
				if query := c.Request().URL.RawQuery; query != "" {
					attrs = append(attrs, slog.String("query", query))
				}
			}
			if cfg.Fields != nil {
				attrs = append(attrs, cfg.Fields(c)...)
			}
			logger.LogAttrs(c.Context(), level, "http request", attrs...)
			return nil
		}
	}
}

func formatConsoleEntry(entry LogEntry) string {
	var out strings.Builder
	status := fmt.Sprint(entry.Status)
	if entry.Color {
		color := "\x1b[32m"
		switch {
		case entry.Level >= slog.LevelError:
			color = "\x1b[31m"
		case entry.Level >= slog.LevelWarn:
			color = "\x1b[33m"
		case entry.Status >= 300:
			color = "\x1b[36m"
		}
		status = color + status + "\x1b[0m"
	}
	c := entry.Context
	fmt.Fprintf(&out, "%s %s %s %q %s %d B client=%q", entry.Time.Format(time.RFC3339),
		status, c.Method(), c.Path(), entry.Elapsed, entry.Bytes, c.RealIP())
	if entry.Query != "" {
		fmt.Fprintf(&out, " query=%q", entry.Query)
	}
	if err := c.Err(); err != nil {
		fmt.Fprintf(&out, " error=%q", err.Error())
	}
	for _, attr := range entry.Fields {
		fmt.Fprintf(&out, " %q=%q", attr.Key, attr.Value.String())
	}
	out.WriteByte('\n')
	return out.String()
}

// Default constructs an app with the access logger and panic recovery
// middleware installed.
func Default(cfgs ...opengo.Config) *opengo.App {
	app := opengo.New(cfgs...)
	app.Use(Logger(), Recover())
	return app
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }
