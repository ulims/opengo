package middleware

import (
	"bufio"
	"compress/gzip"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/ulims/opengo"
)

// GzipConfig configures Gzip.
type GzipConfig struct {
	Level     int // gzip.DefaultCompression if 0
	MinLength int // bodies smaller than this are sent as-is (default 1024)
	// Skip excludes requests (e.g. already-compressed downloads).
	Skip func(c *opengo.Context) bool
}

// Gzip compresses compressible responses (JSON, text, JS, XML, SVG) for
// clients that accept gzip. It buffers until MinLength bytes so small
// envelopes are not inflated, never touches event streams, ranges or
// already-encoded bodies, and pools writers.
func Gzip(cfgs ...GzipConfig) opengo.Middleware {
	var cfg GzipConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if cfg.Level == 0 {
		cfg.Level = gzip.DefaultCompression
	}
	if cfg.MinLength <= 0 {
		cfg.MinLength = 1024
	}
	pool := &sync.Pool{New: func() any {
		w, _ := gzip.NewWriterLevel(nil, cfg.Level)
		return w
	}}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if !acceptsGzip(c.Header("Accept-Encoding")) || c.Method() == http.MethodHead ||
				c.Header("Range") != "" || c.IsWebSocket() || (cfg.Skip != nil && cfg.Skip(c)) {
				return next(c)
			}
			c.Response().Header().Add("Vary", "Accept-Encoding")
			var gw *gzipWriter
			c.Response().Wrap(func(w http.ResponseWriter) http.ResponseWriter {
				gw = &gzipWriter{ResponseWriter: w, pool: pool, min: cfg.MinLength}
				return gw
			})
			err := next(c)
			if err != nil {
				c.Error(err) // render inside the compressor
			}
			gw.Close()
			return nil
		}
	}
}

func acceptsGzip(ae string) bool {
	for part := range strings.SplitSeq(ae, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") && strings.TrimSpace(name) != "*" {
			continue
		}
		if q, ok := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q="); ok {
			if v, err := strconv.ParseFloat(q, 64); err == nil && v == 0 {
				return false
			}
		}
		return true
	}
	return false
}

func compressible(ct string) bool {
	ct = strings.ToLower(ct)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	switch {
	case ct == "text/event-stream":
		return false
	case strings.HasPrefix(ct, "text/"),
		strings.HasSuffix(ct, "json"),
		strings.HasSuffix(ct, "xml"),
		strings.Contains(ct, "javascript"),
		ct == "image/svg+xml", ct == "application/wasm":
		return true
	}
	return false
}

type gzipWriter struct {
	http.ResponseWriter
	pool    *sync.Pool
	gz      *gzip.Writer
	min     int
	status  int
	buf     []byte
	decided bool
	closed  bool
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.status != 0 || g.decided {
		return
	}
	if code < 200 || code == http.StatusSwitchingProtocols {
		g.ResponseWriter.WriteHeader(code)
		return
	}
	g.status = code
	h := g.Header()
	if code == http.StatusNoContent || code == http.StatusNotModified ||
		h.Get("Content-Encoding") != "" || !compressible(h.Get("Content-Type")) {
		g.decide(false)
		return
	}
	if cl, err := strconv.Atoi(h.Get("Content-Length")); err == nil && cl < g.min {
		g.decide(false)
	}
}

func (g *gzipWriter) decide(compress bool) {
	g.decided = true
	if g.status == 0 {
		g.status = http.StatusOK
	}
	if compress {
		h := g.Header()
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		h.Del("Accept-Ranges")
		g.gz = g.pool.Get().(*gzip.Writer)
		g.gz.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(g.status)
	if len(g.buf) > 0 {
		g.write(g.buf)
		g.buf = nil
	}
}

func (g *gzipWriter) write(b []byte) (int, error) {
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.decided {
		return g.write(b)
	}
	g.buf = append(g.buf, b...)
	if len(g.buf) >= g.min {
		g.decide(true)
	}
	return len(b), nil
}

func (g *gzipWriter) Flush() {
	if !g.decided && g.status != 0 {
		g.decide(len(g.buf) >= g.min)
	}
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

func (g *gzipWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(g.ResponseWriter).Hijack()
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// Close finishes the stream and returns the writer to the pool.
func (g *gzipWriter) Close() {
	if g.closed {
		return
	}
	g.closed = true
	if !g.decided && g.status != 0 {
		g.decide(false)
	}
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(nil)
		g.pool.Put(g.gz)
		g.gz = nil
	}
}
