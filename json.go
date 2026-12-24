package opengo

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"
)

// JSONCodec plugs in a faster JSON implementation (sonic, go-json,
// encoding/json/v2…) without build tags:
//
//	opengo.Config{JSON: sonicCodec{}}
type JSONCodec interface {
	Marshal(v any) ([]byte, error)
	NewDecoder(r io.Reader) JSONDecoder
}

// JSONDecoder is the subset of *json.Decoder opengo uses.
type JSONDecoder interface {
	Decode(v any) error
	DisallowUnknownFields()
	More() bool
}

// StdJSON is the default codec (encoding/json). opengo encodes into pooled
// buffers with a reused *json.Encoder, avoiding Marshal's extra copy.
type StdJSON struct{}

func (StdJSON) Marshal(v any) ([]byte, error)      { return json.Marshal(v) }
func (StdJSON) NewDecoder(r io.Reader) JSONDecoder { return json.NewDecoder(r) }

// ---------------------------------------------------------------- buffers

type encBuf struct {
	bytes.Buffer
	enc *json.Encoder
}

var encPool = sync.Pool{New: func() any {
	b := &encBuf{}
	b.Grow(512)
	b.enc = json.NewEncoder(&b.Buffer)
	return b
}}

func getBuf() *encBuf { return encPool.Get().(*encBuf) }

const maxPooledJSONBuffer = 64 << 10

func putBuf(b *encBuf) {
	if b.Cap() > maxPooledJSONBuffer {
		return
	}
	b.Reset()
	encPool.Put(b)
}

// appendValue encodes v into b using the app codec.
func (a *App) appendValue(b *encBuf, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
		return nil
	case string:
		b.Write(appendJSONString(b.AvailableBuffer(), x))
		return nil
	case json.RawMessage:
		if len(x) == 0 {
			b.WriteString("null")
		} else {
			b.Write(x)
		}
		return nil
	case Empty, *Empty:
		b.WriteString("null")
		return nil
	}
	if a.stdJSON {
		if err := b.enc.Encode(v); err != nil {
			return err
		}
		b.Truncate(b.Len() - 1) // Encode appends '\n'
		return nil
	}
	raw, err := a.json.Marshal(v)
	if err != nil {
		return err
	}
	b.Write(raw)
	return nil
}

// ---------------------------------------------------------------- string escaping

const hexDigits = "0123456789abcdef"

// appendJSONString quotes strings with encoding/json's HTML and separator
// escaping. It writes a literal U+FFFD for each invalid UTF-8 byte on all
// supported Go versions.
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if jsonSafe[b] {
			i++
			continue
		}
		if b < utf8.RuneSelf {
			dst = append(dst, s[start:i]...)
			switch b {
			case '\\', '"':
				dst = append(dst, '\\', b)
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xF])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `�`...)
			i += size
			start = i
			continue
		}
		if r == ' ' || r == ' ' {
			dst = append(dst, s[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', hexDigits[r&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

// jsonSafe marks ASCII bytes that appendJSONString copies unchanged: one
// table load per byte instead of six comparisons. Non-ASCII is false and
// takes the rune path.
var jsonSafe = func() (t [256]bool) {
	for b := 0x20; b < utf8.RuneSelf; b++ {
		t[b] = b != '"' && b != '\\' && b != '<' && b != '>' && b != '&'
	}
	return t
}()

// ---------------------------------------------------------------- enterprise envelope

func (b *encBuf) key(k string) { b.WriteString(k) } // k includes `,"name":`

func (b *encBuf) str(s string) { b.Write(appendJSONString(b.AvailableBuffer(), s)) }

func (b *encBuf) optStr(k, v string) {
	if v != "" {
		b.WriteString(k)
		b.str(v)
	}
}

func appendOptionalJSONString(dst []byte, key, value string) []byte {
	if value != "" {
		return appendJSONString(append(dst, key...), value)
	}
	return dst
}

// writeEnterprise encodes APIResponse by hand — same bytes as
// json.Marshal(APIResponse), several times faster and allocation-free for
// the envelope itself.
func (c *Context) writeEnterprise(status int, ok bool, message string, data, meta any, e *Error) error {
	if head := e.cachedHead(status, ok, message, data, meta); head != nil {
		// Error is rendered once per context. Keep its scratch space local
		// to the context so common errors don't need another pool checkout.
		if c.errorBody == nil {
			c.errorBody = make([]byte, 0, 512)
		}
		out := c.appendEnvelopeMetadata(append(c.errorBody[:0], head...))
		if cap(out) <= maxPooledJSONBuffer {
			c.errorBody = out[:0]
		}
		return c.writeJSONBytes(status, out)
	}
	a := c.app
	b := getBuf()
	defer putBuf(b)

	if ok {
		b.WriteString(`{"success":true,"statusCode":`)
	} else {
		b.WriteString(`{"success":false,"statusCode":`)
	}
	b.Write(strconv.AppendInt(b.AvailableBuffer(), int64(status), 10))
	if e != nil {
		b.key(`,"errorCode":`)
		b.str(e.Code)
	}
	b.key(`,"message":`)
	b.str(message)
	b.key(`,"data":`)
	if err := a.appendValue(b, data); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	b.key(`,"meta":`)
	if err := a.appendValue(b, meta); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	b.key(`,"error":`)
	if e != nil {
		b.str(e.Message)
		if len(e.Fields) > 0 {
			b.key(`,"errors":[`)
			for i, f := range e.Fields {
				if i > 0 {
					b.WriteByte(',')
				}
				b.key(`{"field":`)
				b.str(f.Field)
				b.optStr(`,"code":`, f.Code)
				b.key(`,"message":`)
				b.str(f.Message)
				b.WriteByte('}')
			}
			b.WriteByte(']')
		}
		if e.Guidance != nil {
			b.key(`,"guidance":`)
			if err := a.appendValue(b, e.Guidance); err != nil {
				return Internal("Failed to encode response").WithInternal(err)
			}
		}
	} else {
		b.WriteString("null")
	}
	out := c.appendEnvelopeMetadata(b.Bytes())
	b.Buffer = *bytes.NewBuffer(out)
	return c.writeJSONBytes(status, out)
}

func (c *Context) appendEnvelopeMetadata(out []byte) []byte {
	out = append(out, `,"path":`...)
	out = appendJSONString(out, c.req.URL.Path)
	out = appendJSONString(append(out, `,"method":`...), c.req.Method)
	out = append(append(out, `,"timestamp":"`...), c.timestamp()...)
	out = append(out, '"')
	cfg := &c.app.config
	out = appendOptionalJSONString(out, `,"version":`, cfg.Version)
	id := c.Identity()
	out = appendOptionalJSONString(out, `,"requestId":`, id.RequestID)
	out = appendOptionalJSONString(out, `,"correlationId":`, id.CorrelationID)
	out = appendOptionalJSONString(out, `,"traceId":`, id.TraceID)
	out = appendOptionalJSONString(out, `,"environment":`, cfg.Environment)
	out = appendOptionalJSONString(out, `,"instanceId":`, cfg.InstanceID)
	out = appendOptionalJSONString(out, `,"idempotencyKey":`, c.idempotencyKey())
	out = strconv.AppendInt(append(out, `,"responseTime":"`...), time.Since(c.start).Milliseconds(), 10)
	return append(out, "ms\"}\n"...)
}

// Header values shared across requests. The 3-index slice keeps cap == len so
// a later Header().Add never writes into the shared backing array.
var (
	hJSON     = []string{"application/json; charset=utf-8"}[:1:1]
	hNoSniff  = []string{"nosniff"}[:1:1]
	hText     = []string{"text/plain; charset=utf-8"}[:1:1]
	hEventStr = []string{"text/event-stream"}[:1:1]
	hNoCache  = []string{"no-cache"}[:1:1]
)

func (c *Context) writeJSONBytes(status int, body []byte) error {
	h := c.res.Header()
	h["Content-Type"] = hJSON
	h["X-Content-Type-Options"] = hNoSniff
	c.res.WriteHeader(status)
	if c.req.Method == "HEAD" || status == 204 || status == 304 {
		return nil
	}
	_, err := c.res.Write(body)
	return err
}

// timestamp returns the envelope timestamp. Requests served by this pooled
// Context within the same millisecond reuse the formatted bytes.
func (c *Context) timestamp() []byte {
	now := time.Now()
	if ms := now.UnixMilli(); ms != c.tsMilli || c.tsLen == 0 {
		// UTC RFC3339 ends in Z. Insert the fixed millisecond field using
		// the standard library's specialized RFC3339 formatter.
		out := now.UTC().AppendFormat(c.tsBuf[:0], time.RFC3339)
		millis := now.Nanosecond() / 1_000_000
		out = append(out[:len(out)-1], '.', byte('0'+millis/100), byte('0'+millis/10%10), byte('0'+millis%10), 'Z')
		c.tsLen = copy(c.tsBuf[:], out) // out may have outgrown tsBuf; copy keeps it correct
		c.tsMilli = ms
	}
	return c.tsBuf[:c.tsLen]
}
