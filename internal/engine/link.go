package engine

import (
	"errors"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/link"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/wow"
)

// scan reads strips. Linked: only the linked window, which is dropped when it
// vanishes or stays silent for LinkLost. Listening: every window, and the first
// whose strip decodes a hello is adopted. Minimised windows are never captured;
// to a linked one they count as "no frame", so LinkLost applies as for a hidden strip.
func (e *Engine) scan(ws []wow.Window, now time.Time) {
	if e.linked {
		var lw *wow.Window
		for i := range ws {
			if ws[i].HWND == e.hwnd {
				lw = &ws[i]
			}
		}
		if lw != nil {
			if !lw.Minimized { // a minimised window shows nothing: no frame
				e.poll(*lw, now)
			}
			if e.linked && now.Sub(e.lastFrame) < LinkLost {
				return
			}
			if e.linked {
				e.d.Log("engine: no frame from the game for %v: listening again", LinkLost)
			}
		} else {
			e.d.Log("engine: linked window is gone: listening again")
		}
		e.unlink()
	}
	for _, w := range ws {
		if w.Minimized {
			continue // never captured: it has no strip rectangle
		}
		e.poll(w, now)
		if e.linked {
			return
		}
	}
}

// unlink returns to Listening. The nonce is remembered: a hello with the same
// nonce is the same addon load and keeps the sender and the answered slots.
func (e *Engine) unlink() {
	e.linked = false
	e.pending = nil
	e.cmdWait = false
	e.seekWait = false
}

// poll captures one window and acts on the frame it decodes. Any capture or
// decode failure is "no frame".
func (e *Engine) poll(w wow.Window, now time.Time) {
	px, err := e.d.Capture.Capture(w)
	if err != nil {
		e.logLimited(now, "cap", "engine: capture: %v", err)
		return
	}
	m, err := link.DecodeStripMessage(px)
	if err != nil {
		if !errors.Is(err, link.ErrIdle) {
			e.logLimited(now, "dec", "engine: strip: %v", err)
		}
		return
	}
	switch m.Type {
	case protocol.MsgHello:
		e.onHello(w, m, now)
	case protocol.MsgRequest, protocol.MsgQueueRequest, protocol.MsgListRequest, protocol.MsgCommand:
		if !e.linked || w.HWND != e.hwnd {
			return // no hello adopted for this window: no nonce, nothing to act on
		}
		e.lastFrame = now
		switch m.Type {
		case protocol.MsgCommand:
			e.onCommand(m, now)
		case protocol.MsgListRequest:
			e.onListRequest(m, now)
		default:
			e.onRequest(m, now, m.Type == protocol.MsgQueueRequest)
		}
	}
}

// onHello adopts the window (if none is linked) and the hello's nonce, and
// passes the session token to the writer.
//
// A request frame carries only the slot, not the nonce, so the engine cannot
// tell an old request from a new one by content. It does not need to: the strip
// shows one frame at a time and each capture is handled once per tick, so a
// request is only acted on after the tick that saw the window's hello, and
// requests seen with no hello adopted (after unlinking) are ignored. A new
// nonce also forgets the answered slots, so numbering restarts at 1.
func (e *Engine) onHello(w wow.Window, m link.StripMessage, now time.Time) {
	nonce, token, err := link.ParseHello(m.Payload)
	if err != nil {
		e.logLimited(now, "hello", "engine: hello: %v", err)
		return
	}
	if e.linked && w.HWND != e.hwnd {
		return
	}
	if !e.linked {
		e.linked, e.hwnd = true, w.HWND
		e.d.Log("engine: linked to window %#x, nonce %s", w.HWND, link.NonceString(nonce))
	}
	e.lastFrame = now
	// A load that started before the link files existed cannot read the
	// session file and reports token 0, and one that started before they were
	// made again reports the old token. Only the token the writer holds now
	// proves the load read the current files and is past /reload.
	current := token != 0 && token == e.w.Token()
	if e.covers != nil {
		e.covers.OnHello(nonce, e.coversWithLink && current)
	}
	if current {
		e.reload = false
	}
	if e.loads == 0 || nonce != e.loadNonce {
		e.loads, e.loadNonce = e.loads+1, nonce
	}
	if !e.haveNonce || nonce != e.nonce {
		e.haveNonce, e.nonce = true, nonce
		e.w.SetNonce(nonce)
		e.sender = link.NewSender(e.w)
		e.repeatFull = false
		e.dedupe = link.Deduper{}
		e.highest, e.pending, e.cmdWait, e.seekWait = 0, nil, false, false
		e.openedAt = time.Time{} // the store forgot its open sheet with the old load
		e.helloSeen = false
	}
	// OnHello once per distinct (nonce, token), and again if the same pair is
	// still shown helloRepeat later: the addon is still unlinked, so the
	// sentinel may need rewriting.
	if e.helloSeen && e.helloNonce == nonce && e.helloToken == token && now.Sub(e.helloAt) < helloRepeat {
		return
	}
	e.helloSeen, e.helloNonce, e.helloToken, e.helloAt = true, nonce, token, now
	if e.d.Trace != nil {
		e.d.Trace("engine: hello nonce=%s token=%08x", link.NonceString(nonce), token)
	}
	if err := e.w.OnHello(token); err != nil {
		e.d.Log("engine: session token: %v", err)
	}
}
