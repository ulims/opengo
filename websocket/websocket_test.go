package websocket_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/middleware"
	"github.com/ulims/opengo/websocket"
)

// echoServer runs an opengo app whose /ws route echoes messages.
func echoServer(t testing.TB, u websocket.Upgrader) *httptest.Server {
	t.Helper()
	app := opengo.New()
	app.Use(middleware.Gzip(), middleware.ETag()) // must not interfere with upgrades
	app.GET("/ws", websocket.Handler(u, func(c *opengo.Context, conn *websocket.Conn) {
		defer conn.Close()
		for {
			typ, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := conn.WriteMessage(typ, msg); err != nil {
				return
			}
		}
	}))
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)
	return srv
}

func FuzzBinaryMessageRoundTrip(f *testing.F) {
	f.Add([]byte{0, 1, 255})
	f.Add(make([]byte, 126))
	f.Add(make([]byte, 65536))
	srv := echoServer(f, websocket.Upgrader{})
	f.Fuzz(func(t *testing.T, payload []byte) {
		if len(payload) > 128<<10 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, wsURL(srv), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		_ = conn.SetReadDeadline(deadline)
		_ = conn.SetWriteDeadline(deadline)
		if err := conn.WriteMessage(websocket.BinaryMessage, payload); err != nil {
			t.Fatal(err)
		}
		kind, got, err := conn.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(got, payload) {
			t.Fatalf("binary echo: kind %d, got %d bytes, want %d, err %v", kind, len(got), len(payload), err)
		}
	})
}

func wsURL(srv *httptest.Server) string { return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws" }

func dial(t *testing.T, srv *httptest.Server, d websocket.Dialer, h http.Header) *websocket.Conn {
	t.Helper()
	conn, _, err := d.Dial(context.Background(), wsURL(srv), h)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestEchoTextBinaryAndLarge(t *testing.T) {
	srv := echoServer(t, websocket.Upgrader{})
	conn := dial(t, srv, websocket.Dialer{}, nil)
	big := strings.Repeat("x", 70_000) // 64-bit length encoding
	for _, tc := range []struct {
		typ int
		msg string
	}{{websocket.TextMessage, "héllo"}, {websocket.BinaryMessage, "\x00\x01\xff"}, {websocket.TextMessage, ""}, {websocket.TextMessage, strings.Repeat("y", 300)}, {websocket.TextMessage, big}} {
		if err := conn.WriteMessage(tc.typ, []byte(tc.msg)); err != nil {
			t.Fatal(err)
		}
		typ, got, err := conn.ReadMessage()
		if err != nil || typ != tc.typ || string(got) != tc.msg {
			t.Fatalf("echo len %d: typ=%d len=%d err=%v", len(tc.msg), typ, len(got), err)
		}
	}
}

func TestJSONAndConcurrentWriters(t *testing.T) {
	srv := echoServer(t, websocket.Upgrader{})
	conn := dial(t, srv, websocket.Dialer{}, nil)
	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := conn.WriteJSON(map[string]int{"i": i}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	seen := map[int]bool{}
	for range n {
		var v map[string]int
		if err := conn.ReadJSON(&v); err != nil {
			t.Fatal(err)
		}
		seen[v["i"]] = true
	}
	if len(seen) != n {
		t.Fatalf("got %d distinct messages, want %d (interleaved frames?)", len(seen), n)
	}
}

func TestSubprotocolAndOrigin(t *testing.T) {
	srv := echoServer(t, websocket.Upgrader{Subprotocols: []string{"v2", "v1"}})
	conn := dial(t, srv, websocket.Dialer{Subprotocols: []string{"v1", "v2"}}, nil)
	if conn.Subprotocol() != "v1" {
		t.Fatalf("subprotocol = %q, want v1 (first client offer the server supports)", conn.Subprotocol())
	}
	// Cross-site origin is refused with 403.
	_, resp, err := websocket.Dial(context.Background(), wsURL(srv), http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin: err=%v status=%v", err, resp)
	}
	// Same-origin is accepted.
	same := strings.Replace(srv.URL, "127.0.0.1", "127.0.0.1", 1)
	dial(t, srv, websocket.Dialer{}, http.Header{"Origin": {same}})
}

func TestHandshakeErrors(t *testing.T) {
	srv := echoServer(t, websocket.Upgrader{})
	resp, err := http.Get(srv.URL + "/ws") // plain HTTP, no upgrade
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain GET status = %d, want 400", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "8")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUpgradeRequired || resp.Header.Get("Sec-WebSocket-Version") != "13" {
		t.Fatalf("old version: status=%d version=%q", resp.StatusCode, resp.Header.Get("Sec-WebSocket-Version"))
	}
}

func TestAcceptKeyRFCExample(t *testing.T) {
	// RFC 6455 §1.3: key "dGhlIHNhbXBsZSBub25jZQ==" → "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=".
	srv := echoServer(t, websocket.Upgrader{})
	raw := rawHandshake(t, srv, "dGhlIHNhbXBsZSBub25jZQ==")
	defer raw.conn.Close()
	if raw.accept != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("Sec-WebSocket-Accept = %q", raw.accept)
	}
}

// ---------------------------------------------------------------- raw frames

type rawConn struct {
	conn   net.Conn
	br     *bufio.Reader
	accept string
}

func rawHandshake(t *testing.T, srv *httptest.Server, key string) *rawConn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := "GET /ws HTTP/1.1\r\nHost: " + strings.TrimPrefix(srv.URL, "http://") +
		"\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + "\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake: %v %v", resp, err)
	}
	return &rawConn{conn: conn, br: br, accept: resp.Header.Get("Sec-WebSocket-Accept")}
}

// frame builds a client frame; masked unless mask is false.
func frame(fin bool, op byte, payload []byte, mask bool) []byte {
	b0 := op
	if fin {
		b0 |= 0x80
	}
	out := []byte{b0}
	m := byte(0)
	if mask {
		m = 0x80
	}
	switch n := len(payload); {
	case n <= 125:
		out = append(out, m|byte(n))
	case n <= 0xFFFF:
		out = append(out, m|126, byte(n>>8), byte(n))
	default:
		out = append(out, m|127)
		out = binary.BigEndian.AppendUint64(out, uint64(n))
	}
	if !mask {
		return append(out, payload...)
	}
	key := [4]byte{1, 2, 3, 4}
	out = append(out, key[:]...)
	for i, c := range payload {
		out = append(out, c^key[i&3])
	}
	return out
}

// readServerFrame reads one unmasked server frame.
func (r *rawConn) readServerFrame(t *testing.T) (op byte, payload []byte) {
	t.Helper()
	var h [2]byte
	if _, err := io.ReadFull(r.br, h[:]); err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if h[1]&0x80 != 0 {
		t.Fatal("server frame is masked")
	}
	n := int(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		_, _ = io.ReadFull(r.br, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		_, _ = io.ReadFull(r.br, b[:])
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	payload = make([]byte, n)
	if _, err := io.ReadFull(r.br, payload); err != nil {
		t.Fatal(err)
	}
	return h[0] & 0x0F, payload
}

func closeCode(p []byte) int {
	if len(p) < 2 {
		return 0
	}
	return int(binary.BigEndian.Uint16(p))
}

func TestFragmentedMessageWithInterleavedPing(t *testing.T) {
	srv := echoServer(t, websocket.Upgrader{})
	r := rawHandshake(t, srv, "dGhlIHNhbXBsZSBub25jZQ==")
	defer r.conn.Close()
	var msg []byte
	msg = append(msg, frame(false, websocket.TextMessage, []byte("Hel"), true)...)
	msg = append(msg, frame(true, websocket.PingMessage, []byte("p1"), true)...) // control frame mid-message
	msg = append(msg, frame(false, 0, []byte("lo, "), true)...)
	msg = append(msg, frame(true, 0, []byte("world"), true)...)
	if _, err := r.conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	if op, p := r.readServerFrame(t); op != websocket.PongMessage || string(p) != "p1" {
		t.Fatalf("expected pong p1, got op=%d %q", op, p)
	}
	if op, p := r.readServerFrame(t); op != websocket.TextMessage || string(p) != "Hello, world" {
		t.Fatalf("expected reassembled text, got op=%d %q", op, p)
	}
}

func TestProtocolViolationsCloseWithCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		code int
	}{
		{"unmasked client frame", frame(true, websocket.TextMessage, []byte("hi"), false), websocket.CloseProtocolError},
		{"invalid utf8", frame(true, websocket.TextMessage, []byte{0xff, 0xfe}, true), websocket.CloseInvalidFramePayloadData},
		{"continuation without start", frame(true, 0, []byte("x"), true), websocket.CloseProtocolError},
		{"fragmented ping", frame(false, websocket.PingMessage, []byte("x"), true), websocket.CloseProtocolError},
		{"reserved bit", append([]byte{0x80 | 0x40 | websocket.TextMessage}, frame(true, 1, []byte("x"), true)[1:]...), websocket.CloseProtocolError},
		{"too big", frame(true, websocket.BinaryMessage, make([]byte, 2048), true), websocket.CloseMessageTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := echoServer(t, websocket.Upgrader{ReadLimit: 1024})
			r := rawHandshake(t, srv, "dGhlIHNhbXBsZSBub25jZQ==")
			defer r.conn.Close()
			if _, err := r.conn.Write(tc.data); err != nil {
				t.Fatal(err)
			}
			op, p := r.readServerFrame(t)
			if op != websocket.CloseMessage || closeCode(p) != tc.code {
				t.Fatalf("got op=%d code=%d, want close %d", op, closeCode(p), tc.code)
			}
		})
	}
}

func TestCloseHandshake(t *testing.T) {
	srv := echoServer(t, websocket.Upgrader{})
	r := rawHandshake(t, srv, "dGhlIHNhbXBsZSBub25jZQ==")
	defer r.conn.Close()
	payload := websocket.FormatCloseMessage(4001, "bye")
	if _, err := r.conn.Write(frame(true, websocket.CloseMessage, payload, true)); err != nil {
		t.Fatal(err)
	}
	if op, p := r.readServerFrame(t); op != websocket.CloseMessage || closeCode(p) != 4001 {
		t.Fatalf("close echo: op=%d code=%d", op, closeCode(p))
	}

	// Client side: a server-initiated close surfaces as a *CloseError.
	app := opengo.New()
	app.GET("/ws", websocket.Handler(websocket.Upgrader{}, func(_ *opengo.Context, conn *websocket.Conn) {
		_ = conn.CloseGracefully(websocket.CloseGoingAway, "restart", time.Second)
	}))
	srv2 := httptest.NewServer(app)
	defer srv2.Close()
	conn := dial(t, srv2, websocket.Dialer{}, nil)
	_, _, err := conn.ReadMessage()
	if !websocket.IsCloseError(err, websocket.CloseGoingAway) {
		t.Fatalf("err = %v, want close 1001", err)
	}
}
