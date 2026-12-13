package spicetify

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testOrigin = "https://xpui.app.spotify.com"
	// The example key from RFC 6455 section 1.3.
	testKey    = "dGhlIHNhbXBsZSBub25jZQ=="
	testAccept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
)

var testMask = [4]byte{0x37, 0xfa, 0x21, 0x3d}

// harness is an httptest server whose handler runs Accept and reports the
// outcome on channels.
type harness struct {
	t          *testing.T
	srv        *httptest.Server
	addr       string
	conns      chan *Conn
	errs       chan error
	allowCalls atomic.Int32
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, conns: make(chan *Conn, 4), errs: make(chan error, 4)}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r, func(origin, host string) bool {
			h.allowCalls.Add(1)
			return origin == testOrigin && host == h.addr
		})
		if err != nil {
			h.errs <- err
			return
		}
		h.conns <- c
	}))
	t.Cleanup(h.srv.Close)
	h.addr = strings.TrimPrefix(h.srv.URL, "http://")
	return h
}

func (h *harness) headers() map[string]string {
	return map[string]string{
		"Host":                     h.addr,
		"Origin":                   testOrigin,
		"Upgrade":                  "websocket",
		"Connection":               "Upgrade",
		"Sec-WebSocket-Version":    "13",
		"Sec-WebSocket-Key":        testKey,
		"Sec-WebSocket-Extensions": "permessage-deflate; client_max_window_bits",
	}
}

type client struct {
	t  *testing.T
	nc net.Conn
	br *bufio.Reader
}

// rawDial sends a handshake with the given headers (and any extra bytes in
// the same write) and returns the parsed response.
func (h *harness) rawDial(method string, hdr map[string]string, extra []byte) (*client, reply) {
	h.t.Helper()
	nc, err := net.Dial("tcp", h.addr)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { nc.Close() })
	var req bytes.Buffer
	fmt.Fprintf(&req, "%s /ws HTTP/1.1\r\n", method)
	for k, v := range hdr {
		fmt.Fprintf(&req, "%s: %s\r\n", k, v)
	}
	req.WriteString("\r\n")
	req.Write(extra)
	nc.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := nc.Write(req.Bytes()); err != nil {
		h.t.Fatal(err)
	}
	br := bufio.NewReader(nc)
	resp, err := http.ReadResponse(br, &http.Request{Method: method})
	if err != nil {
		h.t.Fatal(err)
	}
	// Only the status and headers are of interest; a 101 has no body and a
	// refusal's is short and complete.
	r := reply{status: resp.StatusCode, header: resp.Header}
	resp.Body.Close()
	return &client{t: h.t, nc: nc, br: br}, r
}

type reply struct {
	status int
	header http.Header
}

// connect completes a valid handshake and returns both ends.
func (h *harness) connect() (*client, *Conn) {
	h.t.Helper()
	c, resp := h.rawDial("GET", h.headers(), nil)
	if resp.status != http.StatusSwitchingProtocols {
		h.t.Fatalf("status = %d, want 101", resp.status)
	}
	return c, h.waitConn()
}

func (h *harness) waitConn() *Conn {
	h.t.Helper()
	select {
	case c := <-h.conns:
		h.t.Cleanup(func() { c.Close() })
		return c
	case err := <-h.errs:
		h.t.Fatalf("Accept failed: %v", err)
	case <-time.After(3 * time.Second):
		h.t.Fatal("no connection accepted")
	}
	return nil
}

func (h *harness) waitErr() error {
	h.t.Helper()
	select {
	case err := <-h.errs:
		return err
	case c := <-h.conns:
		c.Close()
		h.t.Fatal("handshake was accepted")
	case <-time.After(3 * time.Second):
		h.t.Fatal("Accept returned nothing")
	}
	return nil
}

func header(b0 byte, masked bool, n uint64) []byte {
	var m byte
	if masked {
		m = 0x80
	}
	switch {
	case n < 126:
		return []byte{b0, m | byte(n)}
	case n <= 0xffff:
		return binary.BigEndian.AppendUint16([]byte{b0, m | 126}, uint16(n))
	default:
		return binary.BigEndian.AppendUint64([]byte{b0, m | 127}, n)
	}
}

func frame(b0 byte, masked bool, payload []byte) []byte {
	out := header(b0, masked, uint64(len(payload)))
	if !masked {
		return append(out, payload...)
	}
	out = append(out, testMask[:]...)
	for i, b := range payload {
		out = append(out, b^testMask[i%4])
	}
	return out
}

func (c *client) send(b ...[]byte) {
	c.t.Helper()
	c.nc.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.nc.Write(bytes.Join(b, nil)); err != nil {
		c.t.Fatalf("client write: %v", err)
	}
}

// read returns the next server frame; the server must never mask.
func (c *client) read() (b0 byte, payload []byte, err error) {
	c.nc.SetReadDeadline(time.Now().Add(3 * time.Second))
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return 0, nil, err
	}
	if h[1]&0x80 != 0 {
		c.t.Error("server frame is masked")
	}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	payload = make([]byte, n)
	_, err = io.ReadFull(c.br, payload)
	return h[0], payload, err
}

// expectClose wants a close frame with code, or at least an ended stream; a
// reset can swallow the frame on some systems.
func (c *client) expectClose(code uint16) {
	c.t.Helper()
	b0, p, err := c.read()
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			c.t.Fatal("connection stayed open")
		}
		return
	}
	if b0 != 0x88 || len(p) < 2 || binary.BigEndian.Uint16(p) != code {
		c.t.Fatalf("got frame %#x % x, want close %d", b0, p, code)
	}
	c.expectEnded()
}

func (c *client) expectEnded() {
	c.t.Helper()
	for {
		if _, _, err := c.read(); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				c.t.Fatal("connection stayed open")
			}
			return
		}
	}
}

func readText(c *Conn) (string, error) {
	return c.ReadText(time.Now().Add(3 * time.Second))
}

func TestAcceptKeyRFCExample(t *testing.T) {
	if got := acceptKey(testKey); got != testAccept {
		t.Fatalf("acceptKey = %q, want %q", got, testAccept)
	}
}

func TestHandshakeResponse(t *testing.T) {
	h := newHarness(t)
	hdr := h.headers()
	hdr["Sec-WebSocket-Protocol"] = "chat"
	_, resp := h.rawDial("GET", hdr, nil)
	if resp.status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", resp.status)
	}
	if got := resp.header.Get("Sec-WebSocket-Accept"); got != testAccept {
		t.Errorf("accept = %q", got)
	}
	if !strings.EqualFold(resp.header.Get("Upgrade"), "websocket") {
		t.Errorf("Upgrade = %q", resp.header.Get("Upgrade"))
	}
	for _, name := range []string{"Sec-WebSocket-Extensions", "Sec-WebSocket-Protocol"} {
		if v := resp.header.Get(name); v != "" {
			t.Errorf("%s echoed: %q", name, v)
		}
	}
	h.waitConn()
}

func TestRoundTripSizes(t *testing.T) {
	for _, n := range []int{0, 5, 125, 126, 1000, 65535, 65536} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h := newHarness(t)
			c, s := h.connect()
			msg := strings.Repeat("x", n)

			c.send(frame(0x81, true, []byte(msg)))
			got, err := readText(s)
			if err != nil || got != msg {
				t.Fatalf("server read: len %d err %v", len(got), err)
			}

			go func() { _ = s.WriteText(msg) }()
			b0, p, err := c.read()
			if err != nil || b0 != 0x81 || string(p) != msg {
				t.Fatalf("client read: b0 %#x len %d err %v", b0, len(p), err)
			}
		})
	}
}

func TestFirstFrameInHandshakeBytes(t *testing.T) {
	h := newHarness(t)
	_, resp := h.rawDial("GET", h.headers(), frame(0x81, true, []byte("early")))
	if resp.status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", resp.status)
	}
	s := h.waitConn()
	if got, err := readText(s); err != nil || got != "early" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestMultibyteText(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	const msg = "héllo 世界 \U0001F3B5"
	c.send(frame(0x81, true, []byte(msg)))
	if got, err := readText(s); err != nil || got != msg {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestHandshakeRefusals(t *testing.T) {
	tests := []struct {
		name      string
		method    string
		edit      func(h *harness, m map[string]string)
		status    int
		forbidden bool
		// allowSkipped: the refusal came before allow was asked.
		allowSkipped bool
	}{
		{name: "missing origin", edit: func(_ *harness, m map[string]string) { delete(m, "Origin") }, status: 403, forbidden: true, allowSkipped: true},
		{name: "empty origin", edit: func(_ *harness, m map[string]string) { m["Origin"] = "" }, status: 403, forbidden: true, allowSkipped: true},
		{name: "other origin", edit: func(_ *harness, m map[string]string) { m["Origin"] = "https://evil.example" }, status: 403, forbidden: true},
		{name: "other host", edit: func(_ *harness, m map[string]string) { m["Host"] = "localhost:47611" }, status: 403, forbidden: true},
		{name: "wrong version", edit: func(_ *harness, m map[string]string) { m["Sec-WebSocket-Version"] = "8" }, status: 400},
		{name: "missing version", edit: func(_ *harness, m map[string]string) { delete(m, "Sec-WebSocket-Version") }, status: 400},
		{name: "missing key", edit: func(_ *harness, m map[string]string) { delete(m, "Sec-WebSocket-Key") }, status: 400},
		{name: "short key", edit: func(_ *harness, m map[string]string) { m["Sec-WebSocket-Key"] = "c2hvcnQ=" }, status: 400},
		{name: "key not base64", edit: func(_ *harness, m map[string]string) { m["Sec-WebSocket-Key"] = "!!!not base64!!!" }, status: 400},
		{name: "no upgrade", edit: func(_ *harness, m map[string]string) { delete(m, "Upgrade") }, status: 400},
		{name: "no connection", edit: func(_ *harness, m map[string]string) { delete(m, "Connection") }, status: 400},
		{name: "post", method: "POST", edit: func(_ *harness, _ map[string]string) {}, status: 405, allowSkipped: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			hdr := h.headers()
			tc.edit(h, hdr)
			method := tc.method
			if method == "" {
				method = "GET"
			}
			c, resp := h.rawDial(method, hdr, nil)
			if resp.status != tc.status {
				t.Fatalf("status = %d, want %d", resp.status, tc.status)
			}
			err := h.waitErr()
			if tc.forbidden && !errors.Is(err, ErrForbidden) {
				t.Errorf("err = %v, want ErrForbidden", err)
			}
			if !tc.forbidden && errors.Is(err, ErrForbidden) {
				t.Errorf("err = %v, should not be ErrForbidden", err)
			}
			if got := h.allowCalls.Load() == 0; got != tc.allowSkipped {
				t.Errorf("allow skipped = %v, want %v", got, tc.allowSkipped)
			}
			// A refusal is a plain HTTP answer, not an upgrade: no frames.
			if resp.header.Get("Sec-WebSocket-Accept") != "" {
				t.Error("refusal carried an accept key")
			}
			_ = c
		})
	}
}

func TestConnectionHeaderWithSeveralTokens(t *testing.T) {
	h := newHarness(t)
	hdr := h.headers()
	hdr["Connection"] = "keep-alive, Upgrade"
	hdr["Upgrade"] = "WebSocket"
	_, resp := h.rawDial("GET", hdr, nil)
	if resp.status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", resp.status)
	}
	h.waitConn()
}

func TestFragmentReassembly(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	c.send(
		frame(0x01, true, []byte("hel")),
		frame(0x00, true, []byte("lo ")),
		frame(0x80, true, []byte("world")),
	)
	if got, err := readText(s); err != nil || got != "hello world" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestPingAnsweredMidMessage(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	c.send(
		frame(0x01, true, []byte("ab")),
		frame(0x89, true, []byte("beat")),
		frame(0x8a, true, []byte("ignored pong")),
		frame(0x80, true, []byte("cd")),
	)
	if got, err := readText(s); err != nil || got != "abcd" {
		t.Fatalf("got %q, %v", got, err)
	}
	b0, p, err := c.read()
	if err != nil || b0 != 0x8a || string(p) != "beat" {
		t.Fatalf("pong: b0 %#x %q %v", b0, p, err)
	}
}

func TestProtocolErrors(t *testing.T) {
	tests := []struct {
		name string
		raw  [][]byte
	}{
		{"unmasked frame", [][]byte{frame(0x81, false, []byte("hi"))}},
		{"reserved bit", [][]byte{frame(0xc1, true, []byte("hi"))}},
		{"reserved bit 2", [][]byte{frame(0xa1, true, []byte("hi"))}},
		{"binary frame", [][]byte{frame(0x82, true, []byte{1, 2, 3})}},
		{"reserved opcode", [][]byte{frame(0x83, true, nil)}},
		{"reserved control opcode", [][]byte{frame(0x8b, true, nil)}},
		{"continuation without start", [][]byte{frame(0x80, true, []byte("x"))}},
		{"new text inside a message", [][]byte{frame(0x01, true, []byte("a")), frame(0x81, true, []byte("b"))}},
		{"fragmented ping", [][]byte{frame(0x09, true, nil)}},
		{"oversize control frame", [][]byte{frame(0x89, true, bytes.Repeat([]byte("p"), 126))}},
		{"length with top bit", [][]byte{header(0x81, true, 1<<63)}},
		{"one byte close payload", [][]byte{frame(0x88, true, []byte{3})}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			c, s := h.connect()
			c.send(tc.raw...)
			_, err := readText(s)
			if !errors.Is(err, ErrProtocol) {
				t.Fatalf("err = %v, want ErrProtocol", err)
			}
			c.expectClose(1002)
			if err := s.WriteText("late"); err == nil {
				t.Error("write after failure succeeded")
			}
		})
	}
}

func TestOversizeDeclaredLengthNotRead(t *testing.T) {
	for _, n := range []uint64{MaxMessage + 1, 1 << 30, 1<<63 - 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h := newHarness(t)
			c, s := h.connect()
			// Header and mask only: the body never arrives.
			c.send(header(0x81, true, n), testMask[:])
			start := time.Now()
			_, err := readText(s)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
			if time.Since(start) > time.Second {
				t.Error("waited for the body")
			}
			c.expectClose(1009)
		})
	}
}

func TestOversizeAcrossFragments(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	part := bytes.Repeat([]byte("a"), 40000)
	c.send(frame(0x01, true, part), frame(0x80, true, part))
	if _, err := readText(s); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	c.expectClose(1009)
}

func TestInvalidUTF8(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	c.send(frame(0x81, true, []byte{'o', 'k', 0xff, 0xfe}))
	if _, err := readText(s); !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v, want ErrProtocol", err)
	}
	c.expectClose(1007)
}

func TestWriteInvalidUTF8(t *testing.T) {
	h := newHarness(t)
	_, s := h.connect()
	if err := s.WriteText("a\xffb"); err == nil {
		t.Fatal("invalid UTF-8 was written")
	}
	// A refused write is the caller's mistake, not a broken stream.
	if err := s.WriteText("fine"); err != nil {
		t.Fatalf("write after refusal: %v", err)
	}
}

func TestReadDeadline(t *testing.T) {
	h := newHarness(t)
	_, s := h.connect()
	start := time.Now()
	_, err := s.ReadText(time.Now().Add(80 * time.Millisecond))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("deadline ignored")
	}
}

func TestZeroDeadlineBlocksUntilData(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	go func() {
		time.Sleep(100 * time.Millisecond)
		c.send(frame(0x81, true, []byte("late")))
	}()
	if got, err := s.ReadText(time.Time{}); err != nil || got != "late" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCloseHandshake(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	c.send(frame(0x88, true, []byte{0x03, 0xe8, 'b', 'y', 'e'}))
	if _, err := readText(s); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}
	b0, p, err := c.read()
	if err != nil || b0 != 0x88 || len(p) < 2 || binary.BigEndian.Uint16(p) != 1000 {
		t.Fatalf("close echo: %#x % x %v", b0, p, err)
	}
	c.expectEnded()
}

func TestPeerDropsWithoutClose(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	c.nc.Close()
	if _, err := readText(s); err == nil {
		t.Fatal("expected an error")
	}
}

func TestConcurrentWriteText(t *testing.T) {
	const writers, each = 8, 50
	h := newHarness(t)
	c, s := h.connect()

	var wg sync.WaitGroup
	for g := range writers {
		wg.Go(func() {
			for i := range each {
				msg := strings.Repeat(string(rune('a'+g)), 1+(i*977)%5000)
				if err := s.WriteText(msg); err != nil {
					t.Errorf("writer %d: %v", g, err)
					return
				}
			}
		})
	}

	counts := map[byte]int{}
	for range writers * each {
		b0, p, err := c.read()
		if err != nil || b0 != 0x81 || len(p) == 0 {
			t.Fatalf("read: %#x len %d %v", b0, len(p), err)
		}
		if !bytes.Equal(p, bytes.Repeat(p[:1], len(p))) {
			t.Fatal("frames interleaved")
		}
		counts[p[0]]++
	}
	wg.Wait()
	for g := range writers {
		if n := counts[byte('a'+g)]; n != each {
			t.Errorf("writer %d: %d frames, want %d", g, n, each)
		}
	}
}

func TestCloseUnblocksReader(t *testing.T) {
	h := newHarness(t)
	_, s := h.connect()
	done := make(chan error, 1)
	go func() {
		_, err := s.ReadText(time.Time{})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("reader returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reader still blocked after Close")
	}
}

func TestCloseIsIdempotentAndConcurrent(t *testing.T) {
	h := newHarness(t)
	c, s := h.connect()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _ = s.Close() })
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := s.WriteText("x"); err == nil {
		t.Error("write after Close succeeded")
	}
	if _, err := readText(s); err == nil {
		t.Error("read after Close succeeded")
	}
	c.expectClose(1000)
}
