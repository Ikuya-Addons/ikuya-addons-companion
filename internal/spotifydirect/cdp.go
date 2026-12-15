// Package spotifydirect starts the Spotify desktop app with its DevTools
// protocol on private inherited pipes (no port is opened) and exchanges text
// messages with a script running in Spotify's page.
package spotifydirect

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	// maxMessage is the largest incoming DevTools message; a larger one ends
	// the connection.
	maxMessage = 1 << 20
	// eventBuffer is the capacity of the event channel. When it is full the
	// oldest event is dropped.
	eventBuffer = 64
)

var (
	// ErrTooLarge ends a Pipe whose peer sent a message over 1 MiB.
	ErrTooLarge = errors.New("spotifydirect: DevTools message too large")
	// ErrClosed is the reason a Pipe that was closed by its owner reports.
	ErrClosed = errors.New("spotifydirect: pipe closed")
)

// CallError is an error response to a call.
type CallError struct {
	Code    int
	Message string
}

func (e *CallError) Error() string {
	return fmt.Sprintf("devtools error %d: %s", e.Code, e.Message)
}

// Event is a DevTools event the companion acts on.
type Event struct {
	SessionID string
	Method    string
	Params    json.RawMessage
}

// deliveredEvents is the complete list of events the companion acts on.
// Everything else is dropped without looking past the method name.
var deliveredEvents = map[string]bool{
	"Runtime.bindingCalled":     true,
	"Target.targetCreated":      true,
	"Target.targetDestroyed":    true,
	"Target.targetInfoChanged":  true,
	"Target.detachedFromTarget": true,
}

// Pipe speaks the DevTools pipe protocol: JSON messages, each terminated by
// one NUL byte. It is safe for concurrent use.
type Pipe struct {
	r io.ReadCloser
	w io.WriteCloser

	// writeCh feeds the single writer goroutine, so frames reach the wire in
	// the order Call accepted them and a stalled peer never holds a caller
	// past its context.
	writeCh    chan []byte
	writerDone chan struct{} // closed when the writer goroutine has returned

	mu      sync.Mutex // guards nextID, pending, err and the end of the pipe
	nextID  int64
	pending map[int64]chan callResponse
	err     error // set once, when the pipe ends

	events chan Event
	done   chan struct{}
}

type callResponse struct {
	result json.RawMessage
	err    error
}

// NewPipe starts the read loop on r and returns a Pipe that writes to w.
func NewPipe(r io.ReadCloser, w io.WriteCloser) *Pipe {
	p := &Pipe{
		r:       r,
		w:       w,
		pending: make(map[int64]chan callResponse),
		events:  make(chan Event, eventBuffer),
		done:    make(chan struct{}),

		writeCh:    make(chan []byte),
		writerDone: make(chan struct{}),
	}
	go p.writeLoop()
	go p.readLoop()
	return p
}

// Events delivers the events the companion acts on. The channel is closed when
// the pipe ends.
func (p *Pipe) Events() <-chan Event { return p.events }

// Done is closed when the pipe has ended, for whatever reason.
func (p *Pipe) Done() <-chan struct{} { return p.done }

// Err is nil while the pipe runs and the reason it ended afterwards.
func (p *Pipe) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// Close ends the pipe, closes both ends and fails every pending call. It is
// safe to call twice.
func (p *Pipe) Close() error {
	p.end(ErrClosed)
	return nil
}

type outgoing struct {
	ID        int64  `json:"id"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

// Call sends a command and waits for its response. A response with an error
// member returns *CallError. Cancelling ctx abandons the call, at any point
// including while the peer is not reading, and leaves the pipe usable. A write
// that never completes is ended by Close.
func (p *Pipe) Call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch := make(chan callResponse, 1)
	p.mu.Lock()
	if p.err != nil {
		err := p.err
		p.mu.Unlock()
		return nil, err
	}
	p.nextID++
	id := p.nextID
	p.pending[id] = ch
	p.mu.Unlock()

	forget := func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}

	msg, err := json.Marshal(outgoing{ID: id, Method: method, Params: params, SessionID: sessionID})
	if err != nil {
		forget()
		return nil, err
	}
	msg = append(msg, 0)
	select {
	case p.writeCh <- msg:
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	case <-p.done:
		forget()
		return nil, p.Err()
	}

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}

// end ends the pipe once: it records the reason, closes both ends, fails the
// pending calls and wakes everything waiting on Done.
func (p *Pipe) end(reason error) {
	p.mu.Lock()
	if p.err != nil {
		p.mu.Unlock()
		return
	}
	p.err = reason
	pending := p.pending
	p.pending = nil
	p.mu.Unlock()

	// Write end first: a child sees EOF on its input and can exit even if the
	// read end cannot be closed while a read is blocked.
	_ = p.w.Close()
	p.r.Close()
	for _, ch := range pending {
		ch <- callResponse{err: reason} // buffered, one send per call
	}
	close(p.done)
}

// writeLoop is the only goroutine that writes to the peer.
func (p *Pipe) writeLoop() {
	defer close(p.writerDone)
	for {
		select {
		case <-p.done:
			return
		case msg := <-p.writeCh:
			if _, err := p.w.Write(msg); err != nil {
				p.end(err)
				return
			}
		}
	}
}

type incoming struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func splitNUL(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), nil, nil // an unterminated tail is not a message
	}
	return 0, nil, nil
}

func (p *Pipe) readLoop() {
	defer close(p.events)
	sc := bufio.NewScanner(p.r)
	sc.Buffer(make([]byte, 0, 64<<10), maxMessage+1)
	sc.Split(splitNUL)
	for sc.Scan() {
		p.handle(sc.Bytes())
	}
	err := sc.Err()
	switch {
	case errors.Is(err, bufio.ErrTooLong):
		err = ErrTooLarge
	case err == nil:
		err = io.EOF
	}
	p.end(err)
}

func (p *Pipe) handle(raw []byte) {
	var m incoming
	if err := json.Unmarshal(raw, &m); err != nil {
		return // not ours to interpret
	}
	if m.ID != 0 {
		p.mu.Lock()
		ch, ok := p.pending[m.ID]
		delete(p.pending, m.ID)
		p.mu.Unlock()
		if !ok {
			return // an abandoned call
		}
		if m.Error != nil {
			ch <- callResponse{err: &CallError{Code: m.Error.Code, Message: m.Error.Message}}
			return
		}
		ch <- callResponse{result: m.Result}
		return
	}
	if !deliveredEvents[m.Method] {
		return
	}
	ev := Event{SessionID: m.SessionID, Method: m.Method, Params: m.Params}
	// This goroutine is the only sender, so after taking one event out of a
	// full channel the next send cannot block.
	for {
		select {
		case p.events <- ev:
			return
		default:
		}
		select {
		case <-p.events:
		default:
		}
	}
}
