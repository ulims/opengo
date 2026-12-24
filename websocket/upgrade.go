package websocket

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ulims/opengo"
)

// Upgrader turns HTTP requests into WebSocket connections.
type Upgrader struct {
	// Subprotocols the server supports, in preference order of the client's
	// offer. The first client-offered protocol in this list is chosen.
	Subprotocols []string
	// CheckOrigin decides whether a browser origin may connect. Default:
	// no Origin header, or an Origin whose host equals the request Host
	// (same-origin), which stops cross-site WebSocket hijacking.
	CheckOrigin func(r *http.Request) bool
	// ReadLimit caps a whole incoming message (default DefaultReadLimit).
	ReadLimit int64
}

// HandshakeError is returned (and already written as an HTTP response)
// when a request cannot be upgraded.
type HandshakeError struct {
	Status  int
	Message string
}

func (e *HandshakeError) Error() string { return "websocket: " + e.Message }

// Upgrade completes the handshake and takes over the connection. On
// failure it writes an HTTP error response and returns a *HandshakeError.
// responseHeader may add headers (e.g. Set-Cookie) to the 101 response.
func (u Upgrader) Upgrade(w http.ResponseWriter, r *http.Request, responseHeader http.Header) (*Conn, error) {
	fail := func(status int, msg string) (*Conn, error) {
		if status == http.StatusUpgradeRequired {
			w.Header().Set("Sec-WebSocket-Version", "13")
		}
		http.Error(w, http.StatusText(status), status)
		return nil, &HandshakeError{Status: status, Message: msg}
	}
	if r.Method != http.MethodGet {
		return fail(http.StatusMethodNotAllowed, "request method is not GET")
	}
	if !headerHasToken(r.Header, "Connection", "upgrade") || !headerHasToken(r.Header, "Upgrade", "websocket") {
		return fail(http.StatusBadRequest, "not a websocket handshake")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return fail(http.StatusUpgradeRequired, "unsupported Sec-WebSocket-Version")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 16 {
		return fail(http.StatusBadRequest, "invalid Sec-WebSocket-Key")
	}
	check := u.CheckOrigin
	if check == nil {
		check = sameOrigin
	}
	if !check(r) {
		return fail(http.StatusForbidden, "origin not allowed")
	}
	proto := u.chooseSubprotocol(r)

	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return fail(http.StatusInternalServerError, "connection cannot be hijacked (HTTP/2?): "+err.Error())
	}
	_ = conn.SetDeadline(time.Time{}) // drop the server's read/write timeouts

	var b strings.Builder
	b.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ")
	b.WriteString(acceptKey(key))
	b.WriteString("\r\n")
	if proto != "" {
		b.WriteString("Sec-WebSocket-Protocol: " + proto + "\r\n")
	}
	for k, vs := range responseHeader {
		if strings.EqualFold(k, "Sec-WebSocket-Protocol") {
			continue
		}
		for _, v := range vs {
			b.WriteString(k + ": " + strings.NewReplacer("\r", "", "\n", "").Replace(v) + "\r\n")
		}
	}
	b.WriteString("\r\n")
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := conn.Write([]byte(b.String())); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})

	c := newConn(conn, brw.Reader, true, u.ReadLimit)
	c.subprotocol = proto
	return c, nil
}

func (u Upgrader) chooseSubprotocol(r *http.Request) string {
	if len(u.Subprotocols) == 0 {
		return ""
	}
	for _, v := range r.Header.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(v, ",") {
			p = strings.TrimSpace(p)
			for _, s := range u.Subprotocols {
				if p == s {
					return s
				}
			}
		}
	}
	return ""
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// headerHasToken reports whether a comma-separated header contains token.
func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// IsWebSocketUpgrade reports whether r asks for a WebSocket upgrade.
func IsWebSocketUpgrade(r *http.Request) bool {
	return headerHasToken(r.Header, "Connection", "upgrade") && headerHasToken(r.Header, "Upgrade", "websocket")
}

// Handler adapts fn into an opengo route handler: it upgrades the request
// (answering failed handshakes with the proper HTTP error) and calls fn
// with the connection. fn owns the connection and should Close it.
func Handler(u Upgrader, fn func(c *opengo.Context, conn *Conn)) opengo.HandlerFunc {
	return func(c *opengo.Context) error {
		conn, err := u.Upgrade(c.Writer(), c.Request(), nil)
		if err != nil {
			var he *HandshakeError
			if errors.As(err, &he) {
				return nil // the HTTP error response is already written
			}
			return err
		}
		fn(c, conn)
		return nil
	}
}

// ---------------------------------------------------------------- client

// Dialer configures Dial.
type Dialer struct {
	Subprotocols []string
	TLSConfig    *tls.Config
	ReadLimit    int64
	// HandshakeTimeout bounds connecting plus the handshake (default 10s).
	HandshakeTimeout time.Duration
}

// Dial connects to a ws:// or wss:// URL with the default Dialer.
func Dial(ctx context.Context, rawURL string, header http.Header) (*Conn, *http.Response, error) {
	return Dialer{}.Dial(ctx, rawURL, header)
}

// Dial opens a client connection. header adds request headers (Origin,
// Authorization, cookies…). On a failed handshake the server's response is
// returned along with the error.
func (d Dialer) Dial(ctx context.Context, rawURL string, header http.Header) (*Conn, *http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, err
	}
	secure := false
	switch u.Scheme {
	case "ws":
	case "wss":
		secure = true
	default:
		return nil, nil, errors.New("websocket: URL scheme must be ws or wss")
	}
	host := u.Host
	if u.Port() == "" {
		if secure {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	timeout := d.HandshakeTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var nd net.Dialer
	conn, err := nd.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if secure {
		cfg := d.TLSConfig.Clone()
		if cfg == nil {
			cfg = &tls.Config{}
		}
		if cfg.ServerName == "" {
			cfg.ServerName = u.Hostname()
		}
		tc := tls.Client(conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
		conn = tc
	}

	var raw [16]byte
	_, _ = rand.Read(raw[:])
	key := base64.StdEncoding.EncodeToString(raw[:])
	req := &http.Request{
		Method: http.MethodGet,
		URL:    u,
		Host:   u.Host,
		Header: http.Header{},
	}
	for k, vs := range header {
		req.Header[k] = vs
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	if len(d.Subprotocols) > 0 {
		req.Header.Set("Sec-WebSocket-Protocol", strings.Join(d.Subprotocols, ", "))
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols ||
		!headerHasToken(resp.Header, "Upgrade", "websocket") ||
		!headerHasToken(resp.Header, "Connection", "upgrade") ||
		resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		_ = conn.Close()
		return nil, resp, errors.New("websocket: bad handshake (status " + resp.Status + ")")
	}
	_ = conn.SetDeadline(time.Time{})
	c := newConn(conn, br, false, d.ReadLimit)
	c.subprotocol = resp.Header.Get("Sec-WebSocket-Protocol")
	return c, resp, nil
}
