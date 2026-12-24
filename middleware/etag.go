package middleware

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"strings"

	"github.com/ulims/opengo"
)

// ETagConfig configures ETag.
type ETagConfig struct {
	// Strong emits strong validators ("…") instead of weak ones (W/"…").
	// Weak is the default because Gzip and other encoders change the bytes
	// without changing the representation's meaning.
	Strong bool
	// MaxBody is the largest body that is buffered and hashed (default
	// 1 MiB). Larger bodies stream through without an ETag.
	MaxBody int
	// Skip excludes requests.
	Skip func(c *opengo.Context) bool
}

// ETag adds an ETag to successful GET responses and answers 304 Not
// Modified when If-None-Match already holds it, so clients and caches can
// revalidate without downloading the body again.
//
// The tag is a SHA-256 of the body, so it changes exactly when the bytes do.
// A handler may set its own ETag (e.g. a row version); it is then compared
// as-is and the body is not hashed. Streams (Flush), WebSocket upgrades and
// non-200 responses pass straight through. Register ETag inside Gzip
// (app.Use(middleware.Gzip(), middleware.ETag())).
func ETag(cfgs ...ETagConfig) opengo.Middleware {
	var cfg ETagConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 1 << 20
	}
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if c.Method() != http.MethodGet || c.IsWebSocket() || (cfg.Skip != nil && cfg.Skip(c)) {
				return next(c)
			}
			var ew *etagWriter
			c.Response().Wrap(func(w http.ResponseWriter) http.ResponseWriter {
				ew = &etagWriter{ResponseWriter: w, cfg: &cfg, inm: c.Header("If-None-Match")}
				return ew
			})
			err := next(c)
			if err != nil {
				c.Error(err) // render through the writer so errors pass through
			}
			ew.finish()
			return nil
		}
	}
}

type etagWriter struct {
	http.ResponseWriter
	cfg         *ETagConfig
	inm         string
	status      int
	buf         bytes.Buffer
	passthrough bool
	done        bool
}

func (w *etagWriter) WriteHeader(code int) {
	if w.status != 0 || w.passthrough {
		return
	}
	if code < 200 || code == http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.status = code
	if code != http.StatusOK {
		w.pass()
	}
}

func (w *etagWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.passthrough {
		return w.ResponseWriter.Write(b)
	}
	if w.buf.Len()+len(b) > w.cfg.MaxBody {
		w.pass()
		return w.ResponseWriter.Write(b)
	}
	return w.buf.Write(b)
}

// pass stops buffering: the status and anything buffered go out unchanged.
func (w *etagWriter) pass() {
	if w.passthrough {
		return
	}
	w.passthrough = true
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.ResponseWriter.WriteHeader(w.status)
	if w.buf.Len() > 0 {
		_, _ = w.ResponseWriter.Write(w.buf.Bytes())
		w.buf.Reset()
	}
}

// Flush means the handler is streaming: give up on the ETag.
func (w *etagWriter) Flush() {
	w.pass()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *etagWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.passthrough = true
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *etagWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *etagWriter) finish() {
	if w.done {
		return
	}
	w.done = true
	if w.passthrough || w.status == 0 {
		return
	}
	h := w.Header()
	tag := h.Get("ETag")
	if tag == "" {
		sum := sha256.Sum256(w.buf.Bytes())
		tag = `"` + base64.RawURLEncoding.EncodeToString(sum[:16]) + `"`
		if !w.cfg.Strong {
			tag = "W/" + tag
		}
		h.Set("ETag", tag)
	}
	if w.inm != "" && etagMatch(w.inm, tag) {
		for _, k := range []string{"Content-Type", "Content-Length", "Content-Encoding", "X-Content-Type-Options"} {
			h.Del(k)
		}
		w.ResponseWriter.WriteHeader(http.StatusNotModified)
		return
	}
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(w.buf.Bytes())
}

// etagMatch applies If-None-Match's weak comparison (RFC 9110 §13.1.2).
func etagMatch(header, tag string) bool {
	tag = strings.TrimPrefix(tag, "W/")
	for part := range strings.SplitSeq(header, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || strings.TrimPrefix(p, "W/") == tag {
			return true
		}
	}
	return false
}
