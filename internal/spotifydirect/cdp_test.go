package spotifydirect

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// fakePeer is the far end of a Pipe: it reads the requests the Pipe writes and
// writes whatever the test wants the Pipe to read.
type fakePeer struct {
	in  *bufio.Reader  // requests from the Pipe
	out *io.PipeWriter // replies to the Pipe
	inW *io.PipeWriter
}

type request struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	SessionID string          `json:"sessionId"`
}

func newTestPipe(t *testing.T) (*Pipe, *fakePeer) {
	t.Helper()
	toPeerR, toPeerW := io.Pipe()
	fromPeerR, fromPeerW := io.Pipe()
	p := NewPipe(fromPeerR, toPeerW)
	t.Cleanup(func() {
		p.Close()
		fromPeerW.Close()
		toPeerR.Close()
	})
	return p, &fakePeer{in: bufio.NewReader(toPeerR), out: fromPeerW, inW: toPeerW}
}

func (f *fakePeer) read(t *testing.T) request {
	t.Helper()
	s, err := f.in.ReadString(0)
	if err != nil {
		t.Fatalf("peer read: %v", err)
	}
	var r request
	if err := json.Unmarshal([]byte(strings.TrimSuffix(s, "\x00")), &r); err != nil {
		t.Fatalf("peer decode %q: %v", s, err)
	}
	return r
}

func (f *fakePeer) send(t *testing.T, msg string) {
	t.Helper()
	if _, err := f.out.Write([]byte(msg + "\x00")); err != nil {
		t.Fatalf("peer write: %v", err)
	}
}

func ctxTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type callResult struct {
	res json.RawMessage
	err error
}

func TestCallMatchesResponsesOutOfOrder(t *testing.T) {
	p, peer := newTestPipe(t)
	ctx := ctxTimeout(t)
	resA := make(chan callResult, 1)
	resB := make(chan callResult, 1)
	go func() {
		r, err := p.Call(ctx, "", "A.method", map[string]int{"x": 1})
		resA <- callResult{r, err}
	}()
	first := peer.read(t)
	go func() {
		r, err := p.Call(ctx, "sess", "B.method", nil)
		resB <- callResult{r, err}
	}()
	second := peer.read(t)
	if first.ID == second.ID {
		t.Fatalf("ids must differ, both %d", first.ID)
	}
	if first.Method != "A.method" || string(first.Params) != `{"x":1}` || first.SessionID != "" {
		t.Fatalf("first request = %+v", first)
	}
	if second.Method != "B.method" || second.SessionID != "sess" {
		t.Fatalf("second request = %+v", second)
	}
	// Answer the second request first.
	peer.send(t, fmt.Sprintf(`{"id":%d,"sessionId":"sess","result":{"who":"B"}}`, second.ID))
	peer.send(t, fmt.Sprintf(`{"id":%d,"result":{"who":"A"}}`, first.ID))
	a, b := <-resA, <-resB
	if a.err != nil || string(a.res) != `{"who":"A"}` {
		t.Fatalf("A = %s, %v", a.res, a.err)
	}
	if b.err != nil || string(b.res) != `{"who":"B"}` {
		t.Fatalf("B = %s, %v", b.res, b.err)
	}
}

func TestCallOmitsSessionIDAndParamsWhenEmpty(t *testing.T) {
	p, peer := newTestPipe(t)
	go p.Call(ctxTimeout(t), "", "Target.getTargets", nil)
	s, err := peer.in.ReadString(0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "sessionId") || strings.Contains(s, "params") {
		t.Fatalf("sessionId or params present: %q", s)
	}
}

func TestCallErrorResponse(t *testing.T) {
	p, peer := newTestPipe(t)
	done := make(chan error, 1)
	go func() {
		_, err := p.Call(ctxTimeout(t), "", "X.y", nil)
		done <- err
	}()
	req := peer.read(t)
	peer.send(t, fmt.Sprintf(`{"id":%d,"error":{"code":-32601,"message":"not found"}}`, req.ID))
	err := <-done
	var ce *CallError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want *CallError", err)
	}
	if ce.Code != -32601 || ce.Message != "not found" {
		t.Fatalf("CallError = %+v", ce)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Error() = %q", err.Error())
	}
}

func TestCallContextCancelLeavesPipeUsable(t *testing.T) {
	p, peer := newTestPipe(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.Call(ctx, "", "Slow.call", nil)
		done <- err
	}()
	slow := peer.read(t)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	// A late answer to the abandoned call is ignored.
	peer.send(t, fmt.Sprintf(`{"id":%d,"result":{}}`, slow.ID))

	next := make(chan callResult, 1)
	go func() {
		r, err := p.Call(ctxTimeout(t), "", "Next.call", nil)
		next <- callResult{r, err}
	}()
	req := peer.read(t)
	peer.send(t, fmt.Sprintf(`{"id":%d,"result":{"ok":true}}`, req.ID))
	got := <-next
	if got.err != nil || string(got.res) != `{"ok":true}` {
		t.Fatalf("next = %s, %v", got.res, got.err)
	}
	select {
	case <-p.Done():
		t.Fatal("pipe ended")
	default:
	}
}

func TestOversizedMessageEndsPipeAndFailsPending(t *testing.T) {
	p, peer := newTestPipe(t)
	done := make(chan error, 1)
	go func() {
		_, err := p.Call(ctxTimeout(t), "", "X.y", nil)
		done <- err
	}()
	peer.read(t)
	go func() {
		// More than 1 MiB without a terminator.
		peer.out.Write([]byte(`{"id":1,"result":"`))
		peer.out.Write([]byte(strings.Repeat("a", maxMessage+10)))
	}()
	if err := <-done; !errors.Is(err, ErrTooLarge) {
		t.Fatalf("pending err = %v, want ErrTooLarge", err)
	}
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed")
	}
	if !errors.Is(p.Err(), ErrTooLarge) {
		t.Fatalf("Err = %v", p.Err())
	}
	if _, err := p.Call(ctxTimeout(t), "", "After.end", nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("call after end = %v", err)
	}
}

func TestEOFEndsPipe(t *testing.T) {
	p, peer := newTestPipe(t)
	done := make(chan error, 1)
	go func() {
		_, err := p.Call(ctxTimeout(t), "", "X.y", nil)
		done <- err
	}()
	peer.read(t)
	peer.out.Close()
	if err := <-done; !errors.Is(err, io.EOF) {
		t.Fatalf("pending err = %v, want EOF", err)
	}
	<-p.Done()
	if !errors.Is(p.Err(), io.EOF) {
		t.Fatalf("Err = %v", p.Err())
	}
	if _, ok := <-p.Events(); ok {
		t.Fatal("Events not closed")
	}
}

func TestErrNilWhileRunning(t *testing.T) {
	p, _ := newTestPipe(t)
	if p.Err() != nil {
		t.Fatalf("Err = %v", p.Err())
	}
}

func TestUnlistedEventsAreNotDelivered(t *testing.T) {
	p, peer := newTestPipe(t)
	peer.send(t, `{"method":"Page.frameNavigated","params":{"a":1}}`)
	peer.send(t, `{"method":"Network.requestWillBeSent","sessionId":"s","params":{}}`)
	peer.send(t, `{"method":"Runtime.bindingCalled","sessionId":"s1","params":{"name":"b","payload":"hi"}}`)
	select {
	case ev := <-p.Events():
		if ev.Method != "Runtime.bindingCalled" || ev.SessionID != "s1" || string(ev.Params) != `{"name":"b","payload":"hi"}` {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	select {
	case ev := <-p.Events():
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAllListedEventsDelivered(t *testing.T) {
	p, peer := newTestPipe(t)
	methods := []string{"Runtime.bindingCalled", "Target.targetCreated", "Target.targetDestroyed", "Target.targetInfoChanged", "Target.detachedFromTarget"}
	for _, m := range methods {
		peer.send(t, fmt.Sprintf(`{"method":%q,"params":{}}`, m))
	}
	for _, m := range methods {
		select {
		case ev := <-p.Events():
			if ev.Method != m {
				t.Fatalf("got %s, want %s", ev.Method, m)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no event %s", m)
		}
	}
}

func TestEventOverflowDropsOldest(t *testing.T) {
	p, peer := newTestPipe(t)
	const total = 70
	for i := range total {
		peer.send(t, fmt.Sprintf(`{"method":"Target.targetCreated","params":{"n":%d}}`, i))
	}
	// The read loop is sequential, so once this answer is processed every
	// event above has been handled while nobody consumed them.
	done := make(chan error, 1)
	go func() {
		_, err := p.Call(ctxTimeout(t), "", "Sync.call", nil)
		done <- err
	}()
	req := peer.read(t)
	peer.send(t, fmt.Sprintf(`{"id":%d,"result":{}}`, req.ID))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var got []string
	for len(p.Events()) > 0 {
		got = append(got, string((<-p.Events()).Params))
	}
	if len(got) != eventBuffer {
		t.Fatalf("got %d events, want %d", len(got), eventBuffer)
	}
	if got[0] != `{"n":6}` || got[len(got)-1] != `{"n":69}` {
		t.Fatalf("first %s last %s", got[0], got[len(got)-1])
	}
}

func TestCloseTwiceAndFailsPending(t *testing.T) {
	p, peer := newTestPipe(t)
	done := make(chan error, 1)
	go func() {
		_, err := p.Call(ctxTimeout(t), "", "X.y", nil)
		done <- err
	}()
	peer.read(t)
	p.Close()
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Fatalf("pending err = %v, want ErrClosed", err)
	}
	p.Close()
	select {
	case <-p.Done():
	default:
		t.Fatal("Done not closed")
	}
	if !errors.Is(p.Err(), ErrClosed) {
		t.Fatalf("Err = %v", p.Err())
	}
}

func TestCallHonoursContextWhilePeerNotReading(t *testing.T) {
	p, _ := newTestPipe(t) // the peer never reads, so every write stalls
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := p.Call(ctx, "", "Stalled.first", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first call err = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("first call took %v", d)
	}
	// The writer is stuck on the first frame; a second caller still returns.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if _, err := p.Call(ctx2, "", "Stalled.second", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second call err = %v, want DeadlineExceeded", err)
	}
	p.Close()
	select {
	case <-p.writerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("writer goroutine still running after Close")
	}
}

func TestFramesKeepAcceptanceOrder(t *testing.T) {
	p, peer := newTestPipe(t)
	ctx := ctxTimeout(t)
	for i := range 5 {
		go func() { _, _ = p.Call(ctx, "", fmt.Sprintf("Order.m%d", i), nil) }()
		// Wait until the call is on the wire before starting the next.
		if got := peer.read(t); got.Method != fmt.Sprintf("Order.m%d", i) {
			t.Fatalf("frame %d = %s", i, got.Method)
		}
	}
}

// padded returns a Target.targetCreated message of exactly n bytes.
func padded(n int) string {
	const head = `{"method":"Target.targetCreated","params":{"pad":"`
	const tail = `"}}`
	return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
}

func TestMessageOfExactlyTheCapIsDelivered(t *testing.T) {
	p, peer := newTestPipe(t)
	go peer.out.Write([]byte(padded(maxMessage) + "\x00"))
	select {
	case ev := <-p.Events():
		if ev.Method != "Target.targetCreated" || len(ev.Params) < maxMessage-100 {
			t.Fatalf("event = %s, %d bytes", ev.Method, len(ev.Params))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("message of exactly the cap not delivered")
	}
}

func TestMessageOneByteOverTheCapEndsThePipe(t *testing.T) {
	p, peer := newTestPipe(t)
	go peer.out.Write([]byte(padded(maxMessage+1) + "\x00"))
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("pipe did not end")
	}
	if !errors.Is(p.Err(), ErrTooLarge) {
		t.Fatalf("Err = %v", p.Err())
	}
}

func TestMalformedFrameDoesNotStopTheReader(t *testing.T) {
	p, peer := newTestPipe(t)
	peer.send(t, `{"method":"Target.targetCreated","params":{"n":1}}`)
	peer.send(t, `this is { not json`)
	peer.send(t, `{"method":"Target.targetCreated","params":{"n":2}}`)
	for _, want := range []string{`{"n":1}`, `{"n":2}`} {
		select {
		case ev := <-p.Events():
			if string(ev.Params) != want {
				t.Fatalf("params %s, want %s", ev.Params, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing event %s", want)
		}
	}
}
