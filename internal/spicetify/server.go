package spicetify

import (
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// allowedOrigin is what the Spotify desktop client sends as Origin. It only
	// keeps web pages out; the token is what keeps other programs out.
	allowedOrigin = "https://xpui.app.spotify.com"
	// maxUnauthenticated is how many connections may be waiting to say hello.
	maxUnauthenticated = 4
	// A refusal of one kind is logged at most this often.
	refusalLogEvery = time.Hour
)

// helloTimeout is how long a new connection has to send its hello. A variable
// so tests can shorten it.
var helloTimeout = 5 * time.Second

// idleTimeout is how long a paired connection may stay silent. The companion
// pings every pingEvery and the peer's pong counts, so only a dead peer is
// silent this long. The extension's own messages cannot be relied on for
// this: a Spotify window that is minimised or covered has its timers slowed
// to about one a minute, which once dropped a healthy connection every time.
var idleTimeout = 30 * time.Second

// pingEvery is how often a paired connection is pinged.
var pingEvery = 10 * time.Second

// Options configures Start.
type Options struct {
	// Ports are tried in order; the first free one is used.
	Ports []int
	// TokenHash returns the stored SHA-256 hex of the paired token, "" when
	// nothing is paired. It may be called from any goroutine.
	TokenHash func() string
	// SaveTokenHash stores a new hash, or "" to forget it.
	SaveTokenHash func(string) error
	// Log receives rare events only. Nil discards them.
	Log func(string, ...any)
	// CoverDir is the folder prepared covers are kept in between runs; "" for
	// none.
	CoverDir string
	// KeepCovers, if not nil, is asked at each use of CoverDir whether pictures
	// are kept right now.
	KeepCovers func() bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Trim is called, from any goroutine and without a lock held, when a burst
	// of cover work has ended and its memory could be returned to the system.
	// It must not block. Nil for none.
	Trim func()
}

// Status is a snapshot for the companion window.
type Status struct {
	Port           int
	Paired         bool
	Connected      bool
	Code           string // the pairing code to show; empty once paired
	ExtVersion     string
	SpotifyVersion string
	// ProtoMismatch names the side that must be updated ("extension" or
	// "companion") after a hello with another protocol number; empty when
	// the last attempt was fine.
	ProtoMismatch string
}

// Server is the loopback listener and everything hanging off it.
type Server struct {
	o    Options
	pair *Pairing
	src  *Source
	port int
	ln   net.Listener
	srv  *http.Server
	// panicLogged is set once a recovered panic has been logged.
	panicLogged atomic.Bool
	wg          sync.WaitGroup

	closeOnce sync.Once

	mu       sync.Mutex
	closed   bool
	unauth   int
	conns    map[*Conn]struct{}
	refused  map[string]time.Time
	mismatch string
}

// Start listens on the first free port of o.Ports, on 127.0.0.1 only.
func Start(o Options) (*Server, error) {
	if o.SaveTokenHash == nil {
		return nil, errors.New("spicetify: SaveTokenHash is required")
	}
	if o.TokenHash == nil {
		o.TokenHash = func() string { return "" }
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	var ln net.Listener
	var errs []error
	for _, p := range o.Ports {
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err == nil {
			ln = l
			break
		}
		errs = append(errs, err)
	}
	if ln == nil {
		err := errors.Join(errs...)
		if err == nil {
			err = errors.New("no port given")
		}
		o.Log("spicetify: could not listen: %v", err)
		return nil, fmt.Errorf("spicetify: could not listen: %w", err)
	}
	s := &Server{
		o:       o,
		pair:    NewPairing(o.Now, crand.Reader),
		port:    ln.Addr().(*net.TCPAddr).Port,
		ln:      ln,
		conns:   map[*Conn]struct{}{},
		refused: map[string]time.Time{},
	}
	s.src = newSource(o.Now, s.spawn)
	s.src.logf = o.Log
	s.src.trim = o.Trim
	if d := newDiskCovers(o.CoverDir, o.Now, o.Log); d != nil {
		d.on = o.KeepCovers
		s.src.disk = d
		s.spawn(d.Prune)
	}
	s.srv = &http.Server{
		Handler:           http.HandlerFunc(s.handle),
		ReadHeaderTimeout: 5 * time.Second,
		// A request that was refused must not keep its connection open.
		IdleTimeout:    5 * time.Second,
		MaxHeaderBytes: 8 << 10,
		ErrorLog:       log.New(io.Discard, "", 0),
	}
	s.wg.Go(func() {
		// Serve returns ErrServerClosed on Close; anything else means nothing
		// is listening any more.
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logf("spicetify: the listener stopped: %v", err)
		}
	})
	o.Log("spicetify: listening on 127.0.0.1:%d", s.port)
	return s, nil
}

// Close stops listening, closes every connection and waits for the goroutines.
// It is safe to call twice.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		conns := make([]*Conn, 0, len(s.conns))
		for c := range s.conns {
			conns = append(conns, c)
		}
		s.mu.Unlock()
		_ = s.srv.Close()
		_ = s.ln.Close()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	s.wg.Wait()
	return nil
}

// Player returns the extension-fed player.
func (s *Server) Player() *Source { return s.src }

// Status returns a snapshot.
func (s *Server) Status() Status {
	st := Status{Port: s.port, Paired: s.o.TokenHash() != ""}
	if sess := s.src.current(); sess != nil {
		st.Connected = true
		st.ExtVersion = sess.extVersion
		st.SpotifyVersion = sess.spotifyVersion
	}
	if !st.Paired {
		st.Code = s.pair.Code()
	}
	s.mu.Lock()
	st.ProtoMismatch = s.mismatch
	s.mu.Unlock()
	return st
}

// Forget drops the pairing: the stored hash, the current connection, and the
// code that was valid, which is replaced.
func (s *Server) Forget() error {
	if err := s.o.SaveTokenHash(""); err != nil {
		return err
	}
	s.pair.Renew()
	if old := s.src.attach(nil); old != nil {
		_ = old.conn.Close()
	}
	return nil
}

// spawn runs f on a goroutine that Close waits for; false once closed.
func (s *Server) spawn(f func()) bool {
	if !s.enter() {
		return false
	}
	go func() {
		defer s.wg.Done()
		defer s.recovered()
		f()
	}()
	return true
}

// recovered, deferred on a goroutine that works on what the extension sent,
// keeps a panic there from ending the program. The first one is logged with
// its stack.
func (s *Server) recovered() {
	r := recover()
	if r != nil && s.panicLogged.CompareAndSwap(false, true) {
		s.logf("spicetify: panic: %v\n%s", r, debug.Stack())
	}
}

// enter registers one more goroutine with the wait group, unless closing.
func (s *Server) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Add(1)
	return true
}

func (s *Server) allow(origin, host string) bool {
	return origin == allowedOrigin && host == net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port))
}

// refuse logs a refused connection, once an hour per reason.
func (s *Server) refuse(reason string) {
	now := s.o.Now()
	s.mu.Lock()
	last, seen := s.refused[reason]
	doLog := !seen || now.Sub(last) >= refusalLogEvery
	if doLog {
		s.refused[reason] = now
	}
	s.mu.Unlock()
	if doLog {
		s.o.Log("spicetify: refused a connection: %s", reason)
	}
}

func (s *Server) reserveUnauth() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unauth >= maxUnauthenticated {
		return false
	}
	s.unauth++
	return true
}

func (s *Server) releaseUnauth() {
	s.mu.Lock()
	s.unauth--
	s.mu.Unlock()
}

// track remembers conn so Close can reach it; false (and conn closed) when the
// server is already closing.
func (s *Server) track(conn *Conn) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return false
	}
	s.conns[conn] = struct{}{}
	s.mu.Unlock()
	return true
}

func (s *Server) untrack(conn *Conn) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
}

// handle serves one request: the only thing this server does is upgrade.
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	if !s.enter() {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	defer s.wg.Done()
	defer s.recovered()
	if !s.reserveUnauth() {
		s.refuse("too many connections waiting to authenticate")
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	authed := false
	defer func() {
		if !authed {
			s.releaseUnauth()
		}
	}()
	conn, err := Accept(w, r, s.allow)
	if err != nil {
		s.refuse(refusalReason(err))
		return
	}
	if !s.track(conn) {
		return
	}
	defer s.untrack(conn)
	defer func() { _ = conn.Close() }()

	sess, ok := s.authenticate(conn)
	if !ok {
		return
	}
	authed = true
	s.releaseUnauth()
	s.mu.Lock()
	s.mismatch = ""
	s.mu.Unlock()
	if old := s.src.attach(sess); old != nil {
		_ = old.conn.Close()
	}
	defer func() {
		s.src.detach(sess)
		sess.failAll(errDisconnected)
	}()
	s.logf("spicetify: extension connected")
	stopPings := make(chan struct{})
	defer close(stopPings)
	s.spawn(func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-stopPings:
				return
			case <-t.C:
				if conn.Ping() != nil {
					return
				}
			}
		}
	})
	for {
		text, err := conn.ReadTextIdle(idleTimeout)
		if err != nil {
			s.logf("spicetify: extension disconnected: %v", err)
			return
		}
		dispatch(s.src, sess, text)
	}
}

func refusalReason(err error) string {
	switch {
	case errors.Is(err, ErrForbidden):
		return "origin or host not allowed"
	case errors.Is(err, ErrHandshake):
		return "not a WebSocket upgrade"
	}
	return "upgrade failed"
}

func (s *Server) send(conn *Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.WriteText(string(b))
}

// reject tells the peer why, then closes the connection.
func (s *Server) reject(conn *Conn, reason string) {
	_ = s.send(conn, errorMsg{Type: "error", Reason: reason})
	_ = conn.Close()
}

// authenticate reads the hello and checks the code or token. On success it has
// sent welcome and returns the new session; on failure the connection has been
// answered and closed.
func (s *Server) authenticate(conn *Conn) (*session, bool) {
	text, err := conn.ReadText(time.Now().Add(helloTimeout))
	if err != nil {
		return nil, false
	}
	if typ, err := messageType(text); err != nil || typ != "hello" {
		s.reject(conn, "expected hello")
		return nil, false
	}
	h, err := parseHello(text)
	if err != nil {
		s.reject(conn, "bad hello")
		return nil, false
	}
	if h.proto != protoVersion {
		// Informational only: it is set before the peer has proven anything.
		mismatch := "extension"
		if h.proto > protoVersion {
			mismatch = "companion"
		}
		s.mu.Lock()
		s.mismatch = mismatch
		s.mu.Unlock()
		_ = s.send(conn, welcomeMsg{Type: "welcome", Proto: protoVersion})
		_ = conn.Close()
		return nil, false
	}
	var newToken string
	switch {
	case h.token != "":
		if !s.pair.CheckToken(h.token, s.o.TokenHash()) {
			s.reject(conn, "bad token")
			return nil, false
		}
	case h.code != "":
		// While a pairing exists no code is on show, so none is accepted: the
		// user ends the pairing in the companion window first.
		if s.o.TokenHash() != "" {
			s.reject(conn, "already paired; choose Forget the extension in the WoWify window first")
			return nil, false
		}
		token, ok, retry := s.pair.TryCode(h.code)
		if !ok {
			if retry > 0 {
				s.reject(conn, fmt.Sprintf("pairing refused; retry in %d s", int((retry+time.Second-1)/time.Second)))
			} else {
				s.reject(conn, "pairing failed")
			}
			return nil, false
		}
		if err := s.o.SaveTokenHash(HashToken(token)); err != nil {
			s.reject(conn, "could not save the pairing")
			return nil, false
		}
		newToken = token
		s.o.Log("spicetify: extension paired")
	default:
		s.reject(conn, "expected a code or a token")
		return nil, false
	}
	if err := s.send(conn, welcomeMsg{Type: "welcome", Proto: protoVersion, Token: newToken}); err != nil {
		return nil, false
	}
	return newSession(conn, h), true
}

// dispatch applies one message from the extension, once its session exists,
// to src. Anything it cannot make sense of is dropped.
func dispatch(src *Source, sess *session, text string) {
	typ, err := messageType(text)
	if err != nil {
		return
	}
	switch typ {
	case "state":
		if d, err := parseState(text); err == nil {
			src.applyState(sess, d)
		}
	case "queue":
		if t, u, err := parseQueue(text); err == nil {
			src.applyQueue(sess, t, u)
		}
	case "library":
		if items, err := parseLibrary(text); err == nil {
			src.applyLibrary(sess, items)
		}
	case "tracks":
		if id, d, err := parseTracks(text); err == nil {
			sess.resolveTracks(id, d)
		}
	case "search":
		if id, r, err := parseSearchMsg(text); err == nil {
			if r.reason != "" {
				sess.resolve(id, false, r.reason)
			} else {
				sess.resolveSearch(id, r.items, r.ordered)
			}
		}
	case "lyrics":
		if id, d, err := parseLyrics(text); err == nil {
			sess.resolveLyrics(id, d)
		}
	case "cover":
		if id, image, err := parseCover(text); err == nil {
			src.coverSteps(text)
			sess.resolveCover(id, image)
		}
	case "ack":
		if id, ok, reason, err := parseAck(text); err == nil {
			sess.resolve(id, ok, reason)
		}
	}
}

// logf writes a rare event to the log, when there is one.
func (s *Server) logf(format string, args ...any) {
	if s.o.Log != nil {
		s.o.Log(format, args...)
	}
}
