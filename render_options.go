package opengo

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

var (
	hPDF        = []string{MIMEPDF}[:1:1]
	hJavaScript = []string{"application/javascript; charset=utf-8"}[:1:1]
)

// IndentedJSON writes raw JSON with four-space indentation.
func (c *Context) IndentedJSON(status int, v any) error {
	raw := getBuf()
	defer putBuf(raw)
	if err := c.app.appendValue(raw, v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	out := getBuf()
	defer putBuf(out)
	if err := json.Indent(&out.Buffer, raw.Bytes(), "", "    "); err != nil {
		return Internal("Failed to indent JSON response").WithInternal(err)
	}
	return c.writeBody(status, hJSON, out.Bytes())
}

// ASCIIJSON writes raw JSON with non-ASCII characters escaped as JSON
// unicode sequences.
func (c *Context) ASCIIJSON(status int, v any) error {
	raw := getBuf()
	defer putBuf(raw)
	if err := c.app.appendValue(raw, v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	out := getBuf()
	defer putBuf(out)
	for _, r := range raw.String() {
		switch {
		case r <= 0x7f:
			out.WriteByte(byte(r))
		case r <= 0xffff:
			writeJSONEscape(out, r)
		default:
			high, low := utf16.EncodeRune(r)
			writeJSONEscape(out, high)
			writeJSONEscape(out, low)
		}
	}
	return c.writeBody(status, hJSON, out.Bytes())
}

func writeJSONEscape(out *encBuf, r rune) {
	out.WriteString(`\u`)
	out.WriteByte(hexDigits[r>>12&15])
	out.WriteByte(hexDigits[r>>8&15])
	out.WriteByte(hexDigits[r>>4&15])
	out.WriteByte(hexDigits[r&15])
}

// PureJSON writes raw JSON without HTML escaping using encoding/json.
func (c *Context) PureJSON(status int, v any) error {
	b := getBuf()
	defer putBuf(b)
	b.enc.SetEscapeHTML(false)
	defer b.enc.SetEscapeHTML(true)
	if err := b.enc.Encode(v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	return c.writeBody(status, hJSON, b.Bytes())
}

// SecureJSON writes raw JSON and prefixes top-level arrays with
// Config.SecureJSONPrefix (default "while(1);").
func (c *Context) SecureJSON(status int, v any) error {
	b := getBuf()
	defer putBuf(b)
	if err := c.app.appendValue(b, v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(b.Bytes()), []byte("[")) {
		return c.writeBody(status, hJSON, b.Bytes())
	}
	prefix := c.app.config.SecureJSONPrefix
	if prefix == "" {
		prefix = "while(1);"
	}
	out := getBuf()
	defer putBuf(out)
	out.WriteString(prefix)
	out.Write(b.Bytes())
	return c.writeBody(status, hJSON, out.Bytes())
}

// JSONP writes JSON wrapped in an explicit JavaScript callback. Pass a fixed
// application-controlled name or one from an allowlist. The name must be a
// single ASCII JavaScript identifier and can be at most 128 bytes.
func (c *Context) JSONP(status int, callback string, v any) error {
	if !validJSONPCallback(callback) {
		return invalidParam("callback", "invalid_format", "must be a valid JavaScript identifier")
	}
	b := getBuf()
	defer putBuf(b)
	b.WriteString("/**/")
	b.WriteString(callback)
	b.WriteByte('(')
	// The standard encoder escapes characters that are unsafe in HTML.
	if err := b.enc.Encode(v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	b.Truncate(b.Len() - 1)
	b.WriteString(");")
	return c.writeBody(status, hJavaScript, b.Bytes())
}

func validJSONPCallback(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i := range len(name) {
		b := name[i]
		if b == '_' || b == '$' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' ||
			i > 0 && b >= '0' && b <= '9' {
			continue
		}
		return false
	}
	const keywords = " await break case catch class const continue debugger default delete do else enum export" +
		" extends false finally for function if implements import in instanceof interface let new null package" +
		" private protected public return static super switch this throw true try typeof var void while with yield "
	switch name {
	case "eval", "Function", "setInterval", "setTimeout":
		return false
	}
	return !strings.Contains(keywords, " "+name+" ")
}

// PDF serves pre-encoded PDF bytes.
func (c *Context) PDF(status int, data []byte) error {
	return c.writeBody(status, hPDF, data)
}

// DataFromReader streams a response with optional headers and a known length.
// Use -1 for an unknown length. The caller owns the reader. HEAD and statuses
// without a body do not consume it.
func (c *Context) DataFromReader(status int, length int64, contentType string, r io.Reader, headers http.Header) error {
	if length < -1 {
		return Internal("Invalid response content length")
	}
	write := c.canWriteBody(status) && length != 0
	if write && r == nil {
		return Internal("DataFromReader requires a reader")
	}
	h := c.res.Header()
	for key, values := range headers {
		h[http.CanonicalHeaderKey(key)] = slices.Clone(values)
	}
	h.Set("Content-Type", contentType)
	h["X-Content-Type-Options"] = hNoSniff
	h.Del("Content-Length")
	switch {
	case status < http.StatusOK || status == http.StatusNoContent:
	case status == http.StatusResetContent:
		h.Set("Content-Length", "0")
	case length >= 0:
		h.Set("Content-Length", strconv.FormatInt(length, 10))
	}
	c.res.WriteHeader(status)
	if !write {
		return nil
	}
	if length < 0 {
		_, err := io.Copy(c.res, r)
		return err
	}
	_, err := io.CopyN(c.res, r, length)
	return err
}

// StreamSteps invokes step and flushes its output until step returns false,
// an error occurs, or the request is cancelled. HEAD and bodyless statuses
// skip step. The underlying writer must support flushing.
func (c *Context) StreamSteps(status int, contentType string, step func(io.Writer) (bool, error)) error {
	if !c.canWriteBody(status) {
		c.res.Header().Set("Content-Type", contentType)
		return c.NoContent(status)
	}
	if step == nil {
		return Internal("StreamSteps requires a callback")
	}
	ctx := c.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	c.res.Header().Set("Content-Type", contentType)
	c.res.Header()["X-Content-Type-Options"] = hNoSniff
	c.res.WriteHeader(status)
	controller := http.NewResponseController(c.res.Unwrap())
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := step(c.res)
		if err != nil {
			return err
		}
		if err := controller.Flush(); err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
}
