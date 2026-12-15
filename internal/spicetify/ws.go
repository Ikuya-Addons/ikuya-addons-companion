// Package spicetify is the optional local link between the companion and a
// Spicetify extension running inside the Spotify desktop app. It is off unless
// the user switches it on, and listens on the loopback address only.
package spicetify

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// MaxMessage is the largest text message accepted, summed over its fragments.
const MaxMessage = 64 << 10

const (
	// A stalled peer must not block a writer forever.
	writeTimeout = 5 * time.Second
	// Closing is best effort and should not hold anything up for long.
	closeTimeout = time.Second

	handshakeGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxControlLen = 125
)

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA

	closeNormal      = 1000
	closeProtocol    = 1002
	closeInvalidData = 1007
	closeTooBig      = 1009
)

var (
	// ErrForbidden means the Origin or Host of a handshake was not allowed.
	ErrForbidden = errors.New("websocket: origin or host not allowed")
	// ErrHandshake means the upgrade request was malformed.
	ErrHandshake = errors.New("websocket: bad handshake")
	// ErrProtocol means the peer broke the framing rules.
	ErrProtocol = errors.New("websocket: protocol error")
	// ErrTooLarge means a message was longer than MaxMessage.
	ErrTooLarge = errors.New("websocket: message too large")

	errInvalidUTF8 = fmt.Errorf("%w: text is not valid UTF-8", ErrProtocol)
)

// Conn is a server-side WebSocket that carries text messages. ReadText must be
// called from one goroutine at a time; WriteText and Close may be called from
// any goroutine. After any read error the connection is closed.
type Conn struct {
	nc net.Conn
	br io.Reader

	wmu       sync.Mutex // serialises writers and their deadlines
	sentClose atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// Accept upgrades r to a WebSocket. A request with no Origin header, or one
// that allow rejects, is refused with 403 before anything else is looked at;
// a non-GET gets 405 and a malformed handshake 400. Nothing is hijacked on a
// refusal. No extension or subprotocol is ever negotiated, so the peer sends
// plain frames.
func Accept(w http.ResponseWriter, r *http.Request, allow func(origin, host string) bool) (*Conn, error) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, fmt.Errorf("%w: method %s", ErrHandshake, r.Method)
	}
	origin := r.Header.Get("Origin")
	if origin == "" || allow == nil || !allow(origin, r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, ErrForbidden
	}
	var problem string
	keys := r.Header.Values("Sec-WebSocket-Key")
	switch {
	case !hasToken(r.Header, "Connection", "upgrade"):
		problem = "missing Connection: Upgrade"
	case !hasToken(r.Header, "Upgrade", "websocket"):
		problem = "missing Upgrade: websocket"
	case r.Header.Get("Sec-WebSocket-Version") != "13":
		problem = "unsupported version"
		w.Header().Set("Sec-WebSocket-Version", "13")
	case len(keys) != 1 || !validKey(keys[0]):
		problem = "bad Sec-WebSocket-Key"
	}
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return nil, fmt.Errorf("%w: %s", ErrHandshake, problem)
	}

	nc, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "cannot upgrade", http.StatusInternalServerError)
		return nil, fmt.Errorf("websocket: hijack: %w", err)
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptKey(keys[0]) + "\r\n\r\n"
	_ = nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := io.WriteString(nc, resp); err != nil {
		_ = nc.Close()
		return nil, fmt.Errorf("websocket: write handshake: %w", err)
	}
	// The HTTP server may have left its own deadlines on the connection.
	_ = nc.SetDeadline(time.Time{})
	// Read through the server's buffered reader: bytes the client sent right
	// behind the handshake are already in it.
	return &Conn{nc: nc, br: rw.Reader}, nil
}

func acceptKey(key string) string {
	sum := sha1.Sum([]byte(key + handshakeGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func validKey(key string) bool {
	raw, err := base64.StdEncoding.DecodeString(key)
	return err == nil && len(raw) == 16
}

// hasToken reports whether any value of the named header lists token in its
// comma-separated list, ignoring case.
func hasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// ReadText returns the next text message, reassembled and checked as UTF-8.
// deadline bounds the whole message; the zero time means none. Pings are
// answered and pongs dropped on the way. A close frame is echoed and reported
// as io.EOF. Any error, including a timeout, closes the connection.
func (c *Conn) ReadText(deadline time.Time) (string, error) {
	return c.readText(deadline, 0)
}

// ReadTextIdle is ReadText with a limit on silence instead of on the whole
// message: every frame that arrives, a pong included, allows idle more. With
// Ping sent now and then, a peer that is alive but has nothing to say is kept.
func (c *Conn) ReadTextIdle(idle time.Duration) (string, error) {
	return c.readText(time.Now().Add(idle), idle)
}

// Ping sends a ping frame. The peer's WebSocket layer answers with a pong by
// itself, whatever its script is doing.
func (c *Conn) Ping() error {
	return c.writeFrame(opPing, "")
}

func (c *Conn) readText(deadline time.Time, idle time.Duration) (string, error) {
	if err := c.nc.SetReadDeadline(deadline); err != nil {
		_ = c.Close()
		return "", err
	}
	var msg []byte
	inMessage := false
	for {
		fin, op, payload, err := c.readFrame(MaxMessage - len(msg))
		if err == nil && idle > 0 {
			err = c.nc.SetReadDeadline(time.Now().Add(idle))
		}
		if err != nil {
			return "", c.fail(err)
		}
		switch op {
		case opPing:
			if err := c.writeFrame(opPong, string(payload)); err != nil {
				return "", c.fail(err)
			}
		case opPong:
		case opClose:
			code := uint16(closeNormal)
			if len(payload) >= 2 {
				code = echoCloseCode(binary.BigEndian.Uint16(payload))
			}
			c.sendClose(code)
			_ = c.Close()
			return "", io.EOF
		case opText, opContinuation:
			if (op == opText) == inMessage {
				return "", c.fail(fmt.Errorf("%w: unexpected data frame order", ErrProtocol))
			}
			inMessage = true
			msg = append(msg, payload...)
			if fin {
				if !utf8.Valid(msg) {
					return "", c.fail(errInvalidUTF8)
				}
				return string(msg), nil
			}
		}
	}
}

// readFrame reads one client frame. room is how many more data bytes the
// current message may take; the declared length is checked against it before
// any buffer is allocated.
func (c *Conn) readFrame(room int) (fin bool, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return false, 0, nil, err
	}
	fin = h[0]&0x80 != 0
	op = h[0] & 0x0f
	if h[0]&0x70 != 0 {
		return false, 0, nil, fmt.Errorf("%w: reserved bits set", ErrProtocol)
	}
	if h[1]&0x80 == 0 {
		return false, 0, nil, fmt.Errorf("%w: client frame not masked", ErrProtocol)
	}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if err = readMore(c.br, b[:]); err != nil {
			return false, 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if err = readMore(c.br, b[:]); err != nil {
			return false, 0, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
		if n>>63 != 0 {
			return false, 0, nil, fmt.Errorf("%w: length has its top bit set", ErrProtocol)
		}
	}
	switch op {
	case opText, opContinuation:
		if n > uint64(max(room, 0)) {
			return false, 0, nil, ErrTooLarge
		}
	case opPing, opPong, opClose:
		if !fin || n > maxControlLen {
			return false, 0, nil, fmt.Errorf("%w: bad control frame", ErrProtocol)
		}
		if op == opClose && n == 1 {
			return false, 0, nil, fmt.Errorf("%w: close payload of one byte", ErrProtocol)
		}
	case opBinary:
		return false, 0, nil, fmt.Errorf("%w: binary frame", ErrProtocol)
	default:
		return false, 0, nil, fmt.Errorf("%w: reserved opcode %#x", ErrProtocol, op)
	}

	var mask [4]byte
	if err = readMore(c.br, mask[:]); err != nil {
		return false, 0, nil, err
	}
	payload = make([]byte, n)
	if err = readMore(c.br, payload); err != nil {
		return false, 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return fin, op, payload, nil
}

// readMore reads inside a frame, where running out of input is never a clean
// end of stream.
func readMore(r io.Reader, b []byte) error {
	_, err := io.ReadFull(r, b)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// fail closes the connection after err, telling the peer why when the error is
// a protocol one, and returns err.
func (c *Conn) fail(err error) error {
	switch {
	case errors.Is(err, errInvalidUTF8):
		c.sendClose(closeInvalidData)
	case errors.Is(err, ErrTooLarge):
		c.sendClose(closeTooBig)
	case errors.Is(err, ErrProtocol):
		c.sendClose(closeProtocol)
	}
	_ = c.Close()
	return err
}

// WriteText sends s as one text message. It is safe for concurrent use and
// gives up after a short deadline if the peer stops reading, closing the
// connection since a half-written frame cannot be recovered.
func (c *Conn) WriteText(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("websocket: text is not valid UTF-8")
	}
	return c.writeFrame(opText, s)
}

func (c *Conn) writeFrame(op byte, payload string) error {
	buf := appendHeader(nil, 0x80|op, len(payload))
	buf = append(buf, payload...)

	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.sentClose.Load() {
		return net.ErrClosed
	}
	_ = c.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := c.nc.Write(buf); err != nil {
		_ = c.Close()
		return err
	}
	return nil
}

func appendHeader(b []byte, b0 byte, n int) []byte {
	switch {
	case n < 126:
		return append(b, b0, byte(n))
	case n <= 0xffff:
		return binary.BigEndian.AppendUint16(append(b, b0, 126), uint16(n))
	default:
		return binary.BigEndian.AppendUint64(append(b, b0, 127), uint64(n))
	}
}

// sendClose writes a close frame once, if no writer is in the way. It is best
// effort: a connection that is going away anyway is not worth waiting for.
func (c *Conn) sendClose(code uint16) {
	if !c.wmu.TryLock() {
		return
	}
	defer c.wmu.Unlock()
	if !c.sentClose.CompareAndSwap(false, true) {
		return
	}
	buf := appendHeader(nil, 0x80|opClose, 2)
	buf = binary.BigEndian.AppendUint16(buf, code)
	_ = c.nc.SetWriteDeadline(time.Now().Add(closeTimeout))
	_, _ = c.nc.Write(buf)
}

// Close ends the connection. It is idempotent, safe to call while another
// goroutine is blocked in ReadText (which then returns an error), and from
// any goroutine.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		c.sendClose(closeNormal)
		c.closeErr = c.nc.Close()
	})
	return c.closeErr
}

// echoCloseCode is the close code sent back for the one the peer sent: the
// same code when it may appear in a frame (RFC 6455 section 7.4), else a
// normal closure.
func echoCloseCode(code uint16) uint16 {
	switch {
	case code >= 1000 && code <= 1003, code >= 1007 && code <= 1011, code >= 3000 && code <= 4999:
		return code
	}
	return closeNormal
}
