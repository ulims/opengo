package opengo

import (
	"io"
	"net/http"
)

type requestLimitReader struct {
	io.ReadCloser
	remaining int64
	exceeded  *bool
}

func (r *requestLimitReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.remaining -= int64(n)
	if _, limited := err.(*http.MaxBytesError); limited || r.remaining < 0 {
		*r.exceeded = true
	}
	return n, err
}

// SetBodyLimit overrides Config.BodyLimit for this request. Call it before
// reading the body. An explicit positive limit also bounds raw r.Body reads.
// Further overrides can tighten an installed reader. A nonpositive override
// disables the framework default without removing an installed reader limit.
func (c *Context) SetBodyLimit(n int64) {
	if n <= 0 {
		c.bodyLimit = -1
		return
	}
	c.bodyLimit = n
	if c.rawBodyLimit == 0 || n < c.rawBodyLimit {
		c.rawBodyLimit = n
	}
	if !c.bodyRead {
		c.limitRawBody(c.req)
	}
}

func (c *Context) maxBody() int64 {
	limit := c.bodyLimit
	if limit == 0 {
		limit = c.app.config.BodyLimit
	}
	if c.rawBodyLimit > 0 && (limit <= 0 || c.rawBodyLimit < limit) {
		return c.rawBodyLimit
	}
	return limit
}

func (c *Context) limitRawBody(r *http.Request) {
	if c.rawBodyLimit > 0 && r.Body != nil && r.Body != http.NoBody {
		r.Body = c.limitReader(r.Body, c.rawBodyLimit)
	}
}

func (c *Context) limitReader(body io.ReadCloser, limit int64) io.ReadCloser {
	if limit <= 0 || body == nil {
		return body
	}
	if c.bodyExceeded == nil {
		c.bodyExceeded = new(bool)
	}
	if body == c.bodyReader && c.bodyReaderLimit <= limit {
		return body
	}
	// The transport writer lets MaxBytesReader notify net/http on overflow.
	w := c.rw.Unwrap()
	for c := c.parent; c != nil; c = c.parent {
		w = c.rw.Unwrap()
	}
	// Keep the standard reader outermost so net/http.ParseForm recognizes
	// the explicit quota and skips its own 10 MiB fallback limit.
	reader := &requestLimitReader{body, limit, c.bodyExceeded}
	c.bodyReader = http.MaxBytesReader(w, reader, limit)
	c.bodyReaderLimit = limit
	return c.bodyReader
}

func (c *Context) bodyOverLimit() bool {
	return c.bodyExceeded != nil && *c.bodyExceeded
}

func (c *Context) bodyResult(err error) error {
	if c.bodyOverLimit() && !c.res.Committed() {
		return ErrPayloadTooLarge
	}
	return err
}
