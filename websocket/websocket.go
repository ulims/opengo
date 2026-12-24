// Package websocket is a dependency-free RFC 6455 WebSocket implementation
// for opengo (and plain net/http): server upgrades, a small client (Dial),
// fragmentation, ping/pong, the close handshake and UTF-8 validation.
//
//	app.GET("/ws", websocket.Handler(websocket.Upgrader{}, func(c *opengo.Context, conn *websocket.Conn) {
//		defer conn.Close()
//		for {
//			typ, msg, err := conn.ReadMessage()
//			if err != nil {
//				return
//			}
//			_ = conn.WriteMessage(typ, msg)
//		}
//	}))
//
// Reads must happen on one goroutine; writes may come from any number of
// goroutines (they are serialized). Control frames (pings, closes) are
// handled while reading, so keep a reader running.
package websocket

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"
)

// Message types (RFC 6455 opcodes).
const (
	TextMessage   = 1
	BinaryMessage = 2
	CloseMessage  = 8
	PingMessage   = 9
	PongMessage   = 10
)

// Close status codes (RFC 6455 §7.4.1).
const (
	CloseNormalClosure           = 1000
	CloseGoingAway               = 1001
	CloseProtocolError           = 1002
	CloseUnsupportedData         = 1003
	CloseNoStatusReceived        = 1005
	CloseAbnormalClosure         = 1006
	CloseInvalidFramePayloadData = 1007
	ClosePolicyViolation         = 1008
	CloseMessageTooBig           = 1009
	CloseMandatoryExtension      = 1010
	CloseInternalServerErr       = 1011
)

// DefaultReadLimit caps a whole message (default for Upgrader and Dial).
const DefaultReadLimit = 1 << 20

const (
	finBit        = 0x80
	maskBit       = 0x80
	opContinue    = 0
	maxControl    = 125
	writeTimeout  = 10 * time.Second
	websocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

var (
	// ErrReadLimit is returned when a message exceeds the read limit.
	ErrReadLimit = errors.New("websocket: message exceeds read limit")
	// ErrCloseSent is returned when writing after Close.
	ErrCloseSent = errors.New("websocket: close sent")
)

// CloseError is returned by reads after the peer closed the connection.
type CloseError struct {
	Code int
	Text string
}

func (e *CloseError) Error() string {
	s := "websocket: close " + strconv.Itoa(e.Code)
	if e.Text != "" {
		s += " " + e.Text
	}
	return s
}

// IsCloseError reports whether err is a *CloseError with one of codes (any
// code when none are given).
func IsCloseError(err error, codes ...int) bool {
	var ce *CloseError
	if !errors.As(err, &ce) {
		return false
	}
	if len(codes) == 0 {
		return true
	}
	for _, c := range codes {
		if ce.Code == c {
			return true
		}
	}
	return false
}

// Conn is a WebSocket connection.
type Conn struct {
	conn        net.Conn
	br          *bufio.Reader
	isServer    bool
	subprotocol string
	readLimit   int64

	wmu       sync.Mutex
	closeSent bool
	wbuf      []byte

	readErr     error
	pingHandler func(data string) error
	pongHandler func(data string) error
}

func newConn(c net.Conn, br *bufio.Reader, isServer bool, readLimit int64) *Conn {
	if br == nil {
		br = bufio.NewReader(c)
	}
	if readLimit <= 0 {
		readLimit = DefaultReadLimit
	}
	return &Conn{conn: c, br: br, isServer: isServer, readLimit: readLimit}
}

// Subprotocol returns the negotiated subprotocol ("" if none).
func (c *Conn) Subprotocol() string { return c.subprotocol }

// NetConn returns the underlying connection.
func (c *Conn) NetConn() net.Conn { return c.conn }

// LocalAddr / RemoteAddr return the connection's addresses.
func (c *Conn) LocalAddr() net.Addr  { return c.conn.LocalAddr() }
func (c *Conn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

// SetReadDeadline / SetWriteDeadline set I/O deadlines (zero = none).
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

// SetReadLimit caps the size of a whole message (default DefaultReadLimit).
func (c *Conn) SetReadLimit(n int64) { c.readLimit = n }

// SetPingHandler replaces the default ping handler, which answers with a pong.
func (c *Conn) SetPingHandler(h func(data string) error) { c.pingHandler = h }

// SetPongHandler sets a handler for pongs (e.g. to extend a read deadline).
func (c *Conn) SetPongHandler(h func(data string) error) { c.pongHandler = h }

// ---------------------------------------------------------------- reading

// ReadMessage returns the next text or binary message. Pings, pongs and
// close frames are handled on the way. After the peer closes, it returns a
// *CloseError; after any error the connection is unusable.
func (c *Conn) ReadMessage() (messageType int, p []byte, err error) {
	if c.readErr != nil {
		return 0, nil, c.readErr
	}
	typ, p, err := c.readMessage()
	if err != nil {
		c.readErr = err
	}
	return typ, p, err
}

func (c *Conn) readMessage() (int, []byte, error) {
	var (
		msgType int
		msg     []byte
	)
	for {
		fin, op, payload, err := c.readFrame(msgType != 0)
		if err != nil {
			return 0, nil, err
		}
		switch op {
		case PingMessage:
			if err := c.handlePing(string(payload)); err != nil {
				return 0, nil, err
			}
			continue
		case PongMessage:
			if c.pongHandler != nil {
				if err := c.pongHandler(string(payload)); err != nil {
					return 0, nil, err
				}
			}
			continue
		case CloseMessage:
			return 0, nil, c.handleClose(payload)
		case TextMessage, BinaryMessage:
			if msgType != 0 {
				return 0, nil, c.fail(CloseProtocolError, "new message before previous one finished")
			}
			msgType = op
		case opContinue:
			if msgType == 0 {
				return 0, nil, c.fail(CloseProtocolError, "continuation frame without a message")
			}
		default:
			return 0, nil, c.fail(CloseProtocolError, "unknown opcode "+strconv.Itoa(op))
		}
		if int64(len(msg))+int64(len(payload)) > c.readLimit {
			_ = c.fail(CloseMessageTooBig, "message too big")
			return 0, nil, ErrReadLimit
		}
		msg = append(msg, payload...)
		if fin {
			if msgType == TextMessage && !utf8.Valid(msg) {
				return 0, nil, c.fail(CloseInvalidFramePayloadData, "invalid UTF-8 in text message")
			}
			if msg == nil {
				msg = []byte{}
			}
			return msgType, msg, nil
		}
	}
}

// readFrame reads one frame and unmasks its payload.
func (c *Conn) readFrame(inMessage bool) (fin bool, op int, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, c.abnormal(err)
	}
	fin = hdr[0]&finBit != 0
	if hdr[0]&0x70 != 0 {
		return false, 0, nil, c.fail(CloseProtocolError, "reserved bits set (no extensions negotiated)")
	}
	op = int(hdr[0] & 0x0F)
	masked := hdr[1]&maskBit != 0
	if masked != c.isServer {
		if c.isServer {
			return false, 0, nil, c.fail(CloseProtocolError, "client frames must be masked")
		}
		return false, 0, nil, c.fail(CloseProtocolError, "server frames must not be masked")
	}
	n := int64(hdr[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return false, 0, nil, c.abnormal(err)
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return false, 0, nil, c.abnormal(err)
		}
		u := binary.BigEndian.Uint64(b[:])
		if u>>63 != 0 {
			return false, 0, nil, c.fail(CloseProtocolError, "invalid payload length")
		}
		n = int64(u)
	}
	if op >= CloseMessage {
		if !fin {
			return false, 0, nil, c.fail(CloseProtocolError, "fragmented control frame")
		}
		if n > maxControl {
			return false, 0, nil, c.fail(CloseProtocolError, "control frame too long")
		}
	} else if n > c.readLimit {
		_ = c.fail(CloseMessageTooBig, "message too big")
		return false, 0, nil, ErrReadLimit
	}
	var key [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, key[:]); err != nil {
			return false, 0, nil, c.abnormal(err)
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, c.abnormal(err)
	}
	if masked {
		maskBytes(key, payload)
	}
	return fin, op, payload, nil
}

func (c *Conn) handlePing(data string) error {
	if c.pingHandler != nil {
		return c.pingHandler(data)
	}
	err := c.WriteControl(PongMessage, []byte(data), time.Now().Add(writeTimeout))
	if errors.Is(err, ErrCloseSent) {
		return nil
	}
	return err
}

// handleClose answers the peer's close frame and returns the CloseError.
func (c *Conn) handleClose(payload []byte) error {
	ce := &CloseError{Code: CloseNoStatusReceived}
	switch {
	case len(payload) == 1:
		return c.fail(CloseProtocolError, "invalid close payload")
	case len(payload) >= 2:
		ce.Code = int(binary.BigEndian.Uint16(payload))
		ce.Text = string(payload[2:])
		if !validCloseCode(ce.Code) {
			return c.fail(CloseProtocolError, "invalid close code")
		}
		if !utf8.ValidString(ce.Text) {
			return c.fail(CloseInvalidFramePayloadData, "invalid UTF-8 in close reason")
		}
	}
	echo := ce.Code
	if echo == CloseNoStatusReceived {
		echo = CloseNormalClosure
	}
	_ = c.WriteControl(CloseMessage, FormatCloseMessage(echo, ""), time.Now().Add(writeTimeout))
	return ce
}

func validCloseCode(code int) bool {
	switch {
	case code >= 1000 && code <= 1003, code >= 1007 && code <= 1011, code >= 3000 && code <= 4999:
		return true
	}
	return false
}

// fail sends a close frame for a protocol violation and returns the error.
func (c *Conn) fail(code int, reason string) error {
	_ = c.WriteControl(CloseMessage, FormatCloseMessage(code, reason), time.Now().Add(writeTimeout))
	return &CloseError{Code: code, Text: reason}
}

// abnormal maps a transport error (connection dropped without a close frame).
func (c *Conn) abnormal(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &CloseError{Code: CloseAbnormalClosure, Text: "unexpected EOF"}
	}
	return err
}

// ReadJSON reads the next message and decodes it as JSON into v.
func (c *Conn) ReadJSON(v any) error {
	_, p, err := c.ReadMessage()
	if err != nil {
		return err
	}
	return json.Unmarshal(p, v)
}

// ---------------------------------------------------------------- writing

// WriteMessage sends one unfragmented message. Safe for concurrent use.
func (c *Conn) WriteMessage(messageType int, data []byte) error {
	switch messageType {
	case TextMessage, BinaryMessage:
	case CloseMessage, PingMessage, PongMessage:
		return c.WriteControl(messageType, data, time.Time{})
	default:
		return errors.New("websocket: invalid message type " + strconv.Itoa(messageType))
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closeSent {
		return ErrCloseSent
	}
	return c.writeFrame(messageType, data)
}

// WriteJSON sends v as a JSON text message.
func (c *Conn) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMessage(TextMessage, b)
}

// WriteControl sends a ping, pong or close frame (payload ≤ 125 bytes)
// with an optional write deadline. Safe for concurrent use.
func (c *Conn) WriteControl(messageType int, data []byte, deadline time.Time) error {
	if messageType != CloseMessage && messageType != PingMessage && messageType != PongMessage {
		return errors.New("websocket: invalid control message type")
	}
	if len(data) > maxControl {
		return errors.New("websocket: control frame payload too long")
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closeSent {
		return ErrCloseSent
	}
	if !deadline.IsZero() {
		_ = c.conn.SetWriteDeadline(deadline)
		defer c.conn.SetWriteDeadline(time.Time{})
	}
	if messageType == CloseMessage {
		c.closeSent = true
	}
	return c.writeFrame(messageType, data)
}

// writeFrame writes one final frame; the caller holds wmu.
func (c *Conn) writeFrame(op int, data []byte) error {
	b := c.wbuf[:0]
	b = append(b, finBit|byte(op))
	maskFlag := byte(0)
	if !c.isServer {
		maskFlag = maskBit
	}
	switch n := len(data); {
	case n <= 125:
		b = append(b, maskFlag|byte(n))
	case n <= 0xFFFF:
		b = append(b, maskFlag|126, byte(n>>8), byte(n))
	default:
		b = append(b, maskFlag|127)
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	if c.isServer {
		// Header and payload in one writev; the payload is not copied.
		c.wbuf = b
		bufs := net.Buffers{b, data}
		_, err := bufs.WriteTo(c.conn)
		return err
	}
	var key [4]byte
	_, _ = rand.Read(key[:])
	b = append(b, key[:]...)
	start := len(b)
	b = append(b, data...)
	maskBytes(key, b[start:])
	c.wbuf = b
	_, err := c.conn.Write(b)
	return err
}

func maskBytes(key [4]byte, b []byte) {
	for i := range b {
		b[i] ^= key[i&3]
	}
}

// FormatCloseMessage builds a close frame payload.
func FormatCloseMessage(code int, text string) []byte {
	if code == CloseNoStatusReceived {
		return []byte{}
	}
	if len(text) > maxControl-2 {
		text = text[:maxControl-2]
	}
	b := make([]byte, 2+len(text))
	binary.BigEndian.PutUint16(b, uint16(code))
	copy(b[2:], text)
	return b
}

// Close sends a normal close frame (if none was sent yet) and closes the
// connection. For a graceful close that waits for the peer's reply, use
// CloseGracefully.
func (c *Conn) Close() error {
	_ = c.WriteControl(CloseMessage, FormatCloseMessage(CloseNormalClosure, ""), time.Now().Add(time.Second))
	return c.conn.Close()
}

// CloseGracefully sends a close frame with code and reason, waits up to
// timeout for the peer's close frame (discarding other messages), then
// closes the connection. Call it from the reading goroutine.
func (c *Conn) CloseGracefully(code int, reason string, timeout time.Duration) error {
	err := c.WriteControl(CloseMessage, FormatCloseMessage(code, reason), time.Now().Add(timeout))
	if err == nil && c.readErr == nil {
		_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
		for {
			if _, _, rerr := c.ReadMessage(); rerr != nil {
				break
			}
		}
	}
	if cerr := c.conn.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, ErrCloseSent) {
		return nil
	}
	return err
}

// acceptKey computes Sec-WebSocket-Accept for a client key.
func acceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key))
	h.Write([]byte(websocketGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}
