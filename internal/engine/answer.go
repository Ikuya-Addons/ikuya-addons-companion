package engine

import (
	"fmt"
	"time"

	"github.com/wowify/wowify/companion/internal/link"
	"github.com/wowify/wowify/companion/internal/protocol"
)

// onRequest records a request for a slot not answered yet. A repeat of the
// pending slot keeps its first-capture time; a different slot replaces it (the
// addon has moved on).
func (e *Engine) onRequest(m link.StripMessage, now time.Time) {
	slot, err := link.ParseRequest(m.Payload)
	if err != nil {
		e.logLimited(now, "req:"+err.Error(), "engine: request: %v", err)
		return
	}
	if slot == 0 || slot <= e.highest {
		return // already answered, or older than something answered
	}
	if e.pending != nil && e.pending.slot == slot {
		return
	}
	e.pending = &pendingRequest{slot: slot, first: now}
}

// servePending answers the pending request unless a command is still settling.
func (e *Engine) servePending(now time.Time) {
	p := e.pending
	if p == nil || !e.linked {
		return
	}
	if e.player != nil && e.cmdWait {
		if now.Sub(e.lastCmdAt) < CommandSettle {
			return
		}
		// The settle time ran out with no report from the player: the command
		// changed nothing we know of, so the addon's optimistic value may be
		// wrong and "no change" would leave it on screen. A seek is the
		// exception: a forced full state would snap the bar back while the app
		// catches up, and the real position arriving is its confirmation.
		// settleSeek corrects a seek the app ignored, SeekSettle later.
		e.cmdWait = false
		if e.lastCmd != protocol.CmdSeek {
			e.sender.Forget()
		}
	}
	if now.Before(p.retryAt) {
		return
	}
	// The addon dates a position by when it showed the request, so the answer
	// must carry the position as of then, not as of now: an answer held for a
	// command to settle would otherwise run the bar that much ahead.
	full, err := e.sender.Answer(p.slot, asOf(e.state(now), now, p.first), p.first)
	if err != nil {
		// Not marked answered: it stays pending and is retried every AnswerRetry.
		p.retryAt = now.Add(AnswerRetry)
		// Keyed by slot only: the error text embeds a changing temp file name.
		e.logLimited(now, fmt.Sprintf("ans:%d", p.slot), "engine: answer slot=%d failed: %v", p.slot, err)
		return
	}
	e.highest, e.pending = p.slot, nil
	kind := "nochange"
	if full {
		kind = "full"
	}
	took := e.d.Now().Sub(p.first)
	if e.d.Trace != nil {
		e.d.Trace("engine: answer slot=%d kind=%s ms=%d", p.slot, kind, took.Milliseconds())
	}
	if took > LateAnswer {
		// The addon reads a slot once, 0.5 s after showing the request, so a
		// state written this late was probably never read. Send it again in
		// full next time rather than trust that it arrived.
		e.sender.Forget()
		e.logLimited(e.d.Now(), "late", "engine: answer slot=%d was late: ms=%d", p.slot, took.Milliseconds())
	}
	if err := e.w.Sweep(SweepKeep); err != nil {
		e.d.Log("engine: sweep: %v", err)
	}
}

// onCommand runs a command once per (nonce, seq).
func (e *Engine) onCommand(m link.StripMessage, now time.Time) {
	c, err := protocol.ParseCommand(m.Payload)
	if err != nil {
		key := string(append([]byte{m.Seq}, m.Payload...))
		if key != e.badCmd {
			e.badCmd = key
			e.d.Log("engine: command: %v", err)
		}
		return
	}
	if !e.dedupe.Accept(e.nonce, m.Seq, now) {
		return
	}
	e.seekWait = false // a newer command replaces a pending seek rule
	if e.player == nil {
		e.d.Log("engine: command %#x dropped: no media player", c.ID)
		e.sender.Forget() // the addon changed its screen optimistically
		return
	}
	// Only a tick that arrives after the command may release the hold.
	select {
	case <-e.player.Changes():
	default:
	}
	start := e.d.Now()
	err = e.player.Do(c)
	if d := e.d.Now().Sub(start); d > slowDo {
		e.d.Log("engine: command %#x took %v", c.ID, d)
	}
	if err != nil {
		e.d.Log("engine: command %#x: %v", c.ID, err)
		e.sender.Forget() // the app refused: put the true state back on the addon's screen
		return
	}
	e.lastCmdAt, e.cmdWait, e.lastCmd = now, true, c.ID
	e.seekWait, e.seekAt = c.ID == protocol.CmdSeek, now // any newer command replaces the seek rule
}

// asOf returns st, read at now, as it was at the earlier instant then: a
// playing track's position is moved back by the time between the two. The
// position never goes below zero, and a state that is not playing, or a then
// that is not before now, is returned unchanged.
func asOf(st protocol.State, now, then time.Time) protocol.State {
	if !st.Playing || !then.Before(now) {
		return st
	}
	back := now.Sub(then).Milliseconds()
	if back >= int64(st.PositionMs) {
		st.PositionMs = 0
	} else {
		st.PositionMs -= uint32(back)
	}
	return st
}
