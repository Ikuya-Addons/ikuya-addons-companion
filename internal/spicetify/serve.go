package spicetify

import (
	"encoding/json"
	"errors"
	"os"
	"time"
)

// startOverEvery is the least time between two "start over" answers to
// messages that arrive while there is no session.
const startOverEvery = 5 * time.Second

// Test seams: the clock and the handler of one message.
var (
	trustedNow     = time.Now
	handleMessage  = dispatch
	startOverError = errorMsg{Type: "error", Reason: "start over"}
)

// MessageConn is a connection that carries the extension's text messages. The
// websocket Conn is one; so is anything else the companion sets up itself.
type MessageConn interface {
	// ReadTextIdle returns the next message. When none arrived within idle it
	// fails with an error matching os.ErrDeadlineExceeded and may be called
	// again.
	ReadTextIdle(idle time.Duration) (string, error)
	WriteText(s string) error
	Close() error
}

// A Prober is a MessageConn that can ask its page whether it still answers,
// without the page's own timers having to run. A Spotify window that is
// minimised or covered has its timers slowed to about one a minute, so its
// extension is silent for longer than the idle limit while nothing is wrong.
type Prober interface {
	// Probe returns nil when the page answered just now.
	Probe() error
}

// ServeTrusted feeds src from an extension reached over conn, a connection the
// companion made itself to a page it started, so there is no pairing: a hello
// is answered with welcome and the messages after it are applied to src
// exactly as the link server applies them. The page can start over at any
// time (Spotify reloads it); each new hello replaces the session before it.
//
// An extension that stays silent for longer than the idle limit is dropped,
// unless conn is a Prober and its page still answers.
// It does not know that, so the next message it sends while there is no
// session is answered with an error (at most once every five seconds), which
// makes it close its connection and say hello again on a new one. ServeTrusted returns when conn fails, with that
// error, having detached whatever it attached. It never closes conn. logf, if
// not nil, gets the rare events.
func ServeTrusted(src *Source, conn MessageConn, logf func(string, ...any)) error {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var sess *session
	drop := func() {
		if sess == nil {
			return
		}
		src.detach(sess)
		sess.failAll(errDisconnected)
		sess = nil
	}
	defer drop()
	var lastStartOver time.Time
	startOver := func() {
		now := trustedNow()
		if !lastStartOver.IsZero() && now.Sub(lastStartOver) < startOverEvery {
			return
		}
		lastStartOver = now
		if b, err := json.Marshal(startOverError); err == nil {
			_ = conn.WriteText(string(b))
		}
	}
	handle := func(sess *session, text string) {
		defer func() {
			if recover() != nil {
				// The message is not logged: it can carry what the player listens to.
				logf("spotify: a message from the extension could not be handled")
				drop()
			}
		}()
		handleMessage(src, sess, text)
	}
	for {
		text, err := conn.ReadTextIdle(idleTimeout)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			// A session whose page still answers is kept even if the script's own loop is
			// silent; a reloaded page says hello again and replaces it.
			if p, ok := conn.(Prober); ok && sess != nil && p.Probe() == nil {
				continue
			}
			if sess != nil {
				logf("spotify: the extension in Spotify went quiet")
				drop()
			}
			continue
		}
		if err != nil {
			return err
		}
		typ, err := messageType(text)
		if err != nil {
			continue
		}
		if typ != "hello" {
			if sess != nil {
				handle(sess, text)
			} else {
				startOver()
			}
			continue
		}
		h, err := parseHello(text)
		if err != nil {
			continue
		}
		drop()
		welcome, err := json.Marshal(welcomeMsg{Type: "welcome", Proto: protoVersion})
		if err != nil {
			continue
		}
		if conn.WriteText(string(welcome)) != nil {
			continue // the page went away; it says hello again when it is back
		}
		if h.proto != protoVersion {
			// Both scripts ship inside the companion, so this means a build
			// mistake. The extension stops by itself on the welcome it got.
			logf("spotify: the extension in Spotify speaks version %d, the companion %d", h.proto, protoVersion)
			continue
		}
		sess = newSession(conn, h)
		if old := src.attach(sess); old != nil && old.conn != nil && old.conn != conn {
			_ = old.conn.Close()
		}
		logf("spotify: the extension in Spotify connected")
	}
}
