package spicetify

import (
	"encoding/json"
	"errors"
	"os"
	"time"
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

// ServeTrusted feeds src from an extension reached over conn, a connection the
// companion made itself to a page it started, so there is no pairing: a hello
// is answered with welcome and the messages after it are applied to src
// exactly as the link server applies them. The page can start over at any
// time (Spotify reloads it); each new hello replaces the session before it.
//
// An extension that stays silent for longer than the idle limit is dropped
// until it says hello again. ServeTrusted returns when conn fails, with that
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
	for {
		text, err := conn.ReadTextIdle(idleTimeout)
		if errors.Is(err, os.ErrDeadlineExceeded) {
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
				dispatch(src, sess, text)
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
