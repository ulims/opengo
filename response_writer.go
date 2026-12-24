package opengo

import (
	"bufio"
	"errors"
	"net"
	"net/http"
)

// ResponseWriter wraps http.ResponseWriter to track status, size and whether
// the response has been committed. It forwards Flush, Hijack (WebSockets) and
// supports http.ResponseController through Unwrap.
type ResponseWriter struct {
	w         http.ResponseWriter
	status    int
	size      int64
	committed bool
	before    []func()
}

func newResponseWriter(w http.ResponseWriter) *ResponseWriter {
	return &ResponseWriter{w: w}
}

func (rw *ResponseWriter) reset(w http.ResponseWriter) {
	rw.w = w
	rw.status = 0
	rw.size = 0
	rw.committed = false
	rw.before = rw.before[:0]
}

// Before registers fn to run right before the status line is written. Use it
// for headers that depend on the whole request (e.g. X-Response-Time).
func (rw *ResponseWriter) Before(fn func()) {
	rw.before = append(rw.before, fn)
}

func (rw *ResponseWriter) Header() http.Header { return rw.w.Header() }

func (rw *ResponseWriter) WriteHeader(status int) {
	if rw.committed {
		return
	}
	// 1xx informational responses do not commit the response.
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		rw.w.WriteHeader(status)
		return
	}
	for i := len(rw.before) - 1; i >= 0; i-- {
		rw.before[i]()
	}
	rw.status = status
	rw.committed = true
	rw.w.WriteHeader(status)
}

func (rw *ResponseWriter) Write(b []byte) (int, error) {
	if !rw.committed {
		rw.WriteHeader(http.StatusOK)
	}
	n, err := rw.w.Write(b)
	rw.size += int64(n)
	return n, err
}

// Status returns the written status (0 if nothing was written yet).
func (rw *ResponseWriter) Status() int { return rw.status }

// Size returns the number of body bytes written.
func (rw *ResponseWriter) Size() int64 { return rw.size }

// Committed reports whether the status line has been written.
func (rw *ResponseWriter) Committed() bool { return rw.committed }

// Unwrap returns the underlying writer (used by http.ResponseController).
func (rw *ResponseWriter) Unwrap() http.ResponseWriter { return rw.w }

// Pusher returns the underlying HTTP/2 server push capability, if the
// transport and response middleware expose it.
func (rw *ResponseWriter) Pusher() http.Pusher {
	w := rw.w
	for w != nil {
		if p, ok := w.(http.Pusher); ok {
			return p
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = unwrapper.Unwrap()
	}
	return nil
}

// Flush implements http.Flusher.
func (rw *ResponseWriter) Flush() {
	if !rw.committed {
		rw.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(rw.w).Flush()
}

// Hijack implements http.Hijacker so WebSocket upgrades keep working.
func (rw *ResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buf, err := http.NewResponseController(rw.w).Hijack()
	if err == nil {
		if rw.status == 0 {
			rw.status = http.StatusSwitchingProtocols
		}
		rw.committed = true
	}
	if errors.Is(err, http.ErrNotSupported) {
		return nil, nil, errors.New("opengo: underlying ResponseWriter does not implement http.Hijacker")
	}
	return conn, buf, err
}

// Wrap replaces the underlying writer with fn(current), for compression or
// mirroring middleware. Status/size tracking stays on this writer.
func (rw *ResponseWriter) Wrap(fn func(http.ResponseWriter) http.ResponseWriter) {
	rw.w = fn(rw.w)
}
