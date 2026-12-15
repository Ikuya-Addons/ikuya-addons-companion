package spotifydirect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const pageURL = "https://xpui.app.spotify.com/index.html"

func pageInfo(id, url string) string {
	return fmt.Sprintf(`{"targetId":%q,"type":"page","title":"","url":%q,"attached":false}`, id, url)
}

// fakeBrowser answers the DevTools requests a Conn makes and records them.
type fakeBrowser struct {
	peer *fakePeer

	mu      sync.Mutex
	log     []request
	targets []string // target infos returned by Target.getTargets
	// onRequest, when set, may return a result that replaces the default one.
	onRequest func(r request) (string, bool)
}

func newFakeBrowser(t *testing.T) (*Pipe, *fakeBrowser) {
	t.Helper()
	p, peer := newTestPipe(t)
	b := &fakeBrowser{peer: peer}
	go b.serve()
	return p, b
}

func (b *fakeBrowser) setTargets(infos ...string) {
	b.mu.Lock()
	b.targets = infos
	b.mu.Unlock()
}

func (b *fakeBrowser) serve() {
	for {
		s, err := b.peer.in.ReadString(0)
		if err != nil {
			return
		}
		var r request
		if json.Unmarshal([]byte(strings.TrimSuffix(s, "\x00")), &r) != nil {
			return
		}
		b.mu.Lock()
		b.log = append(b.log, r)
		result := "{}"
		custom := b.onRequest
		var targets []string
		targets = append(targets, b.targets...)
		b.mu.Unlock()
		handled := false
		if custom != nil {
			if res, ok := custom(r); ok {
				result, handled = res, true
			}
		}
		if !handled {
			switch r.Method {
			case "Target.getTargets":
				result = `{"targetInfos":[` + strings.Join(targets, ",") + `]}`
			case "Target.attachToTarget":
				var p struct {
					TargetID string `json:"targetId"`
				}
				_ = json.Unmarshal(r.Params, &p)
				result = fmt.Sprintf(`{"sessionId":"S-%s"}`, p.TargetID)
			}
		}
		b.emit(fmt.Sprintf(`{"id":%d,"result":%s}`, r.ID, result))
	}
}

func (b *fakeBrowser) emit(msg string) {
	_, _ = b.peer.out.Write([]byte(msg + "\x00"))
}

func (b *fakeBrowser) requests() []request {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]request(nil), b.log...)
}

// methods lists "Method" or "Method@session" for every request so far.
func (b *fakeBrowser) methods() []string {
	var out []string
	for _, r := range b.requests() {
		if r.SessionID != "" {
			out = append(out, r.Method+"@"+r.SessionID)
		} else {
			out = append(out, r.Method)
		}
	}
	return out
}

func (b *fakeBrowser) count(method, session string) int {
	n := 0
	for _, r := range b.requests() {
		if r.Method == method && r.SessionID == session {
			n++
		}
	}
	return n
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fastPolling(t *testing.T, limit time.Duration) {
	t.Helper()
	oldPoll, oldLimit := pollInterval, findLimit
	pollInterval, findLimit = 2*time.Millisecond, limit
	t.Cleanup(func() { pollInterval, findLimit = oldPoll, oldLimit })
}

func attach(t *testing.T, p *Pipe, scripts ...string) *Conn {
	t.Helper()
	c, err := Attach(ctxTimeout(t), p, scripts)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func bindingEvent(session, name, payload string) string {
	params, _ := json.Marshal(map[string]any{"name": name, "payload": payload, "executionContextId": 1})
	return fmt.Sprintf(`{"method":"Runtime.bindingCalled","sessionId":%q,"params":%s}`, session, params)
}

func TestAttachSequence(t *testing.T) {
	fastPolling(t, 5*time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(
		pageInfo("T0", "https://example.com/"),
		pageInfo("T00", "https://xpui.app.spotify.com.evil.example/"),
		fmt.Sprintf(`{"targetId":"W","type":"service_worker","url":%q}`, pageURL),
		pageInfo("T1", pageURL),
	)
	attach(t, p, "window.a=1", "window.b=2")

	want := []string{
		"Target.setDiscoverTargets",
		"Target.getTargets",
		"Target.attachToTarget",
		"Runtime.enable@S-T1",
		"Page.enable@S-T1",
		"Runtime.addBinding@S-T1",
		"Page.addScriptToEvaluateOnNewDocument@S-T1",
		"Runtime.evaluate@S-T1",
		"Page.addScriptToEvaluateOnNewDocument@S-T1",
		"Runtime.evaluate@S-T1",
	}
	if got := b.methods(); !reflect.DeepEqual(got, want) {
		t.Fatalf("methods:\n got %v\nwant %v", got, want)
	}
	reqs := b.requests()
	params := func(i int) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(reqs[i].Params, &m); err != nil {
			t.Fatalf("params %d: %v", i, err)
		}
		return m
	}
	if m := params(0); m["discover"] != true {
		t.Fatalf("setDiscoverTargets params %v", m)
	}
	if m := params(2); m["targetId"] != "T1" || m["flatten"] != true {
		t.Fatalf("attachToTarget params %v", m)
	}
	if m := params(5); m["name"] != "__wowifySend" {
		t.Fatalf("addBinding params %v", m)
	}
	if m := params(6); m["source"] != "window.a=1" {
		t.Fatalf("addScript params %v", m)
	}
	if m := params(7); m["expression"] != "window.a=1" {
		t.Fatalf("evaluate params %v", m)
	}
	if m := params(8); m["source"] != "window.b=2" {
		t.Fatalf("addScript params %v", m)
	}
	if m := params(9); m["expression"] != "window.b=2" {
		t.Fatalf("evaluate params %v", m)
	}
}

func TestAttachWaitsForPage(t *testing.T) {
	fastPolling(t, 5*time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T0", "https://example.com/"))
	go func() {
		time.Sleep(30 * time.Millisecond)
		b.setTargets(pageInfo("T0", "https://example.com/"), pageInfo("T1", pageURL))
	}()
	attach(t, p)
	if b.count("Runtime.enable", "S-T1") != 1 {
		t.Fatalf("not attached to T1: %v", b.methods())
	}
	if b.count("Runtime.enable", "S-T0") != 0 {
		t.Fatal("attached to the wrong page")
	}
}

func TestAttachNoPageIsAnError(t *testing.T) {
	fastPolling(t, 40*time.Millisecond)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T0", "https://example.com/"))
	start := time.Now()
	c, err := Attach(ctxTimeout(t), p, nil)
	if err == nil {
		c.Close()
		t.Fatal("Attach succeeded without a Spotify page")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if b.count("Target.attachToTarget", "") != 0 {
		t.Fatal("attached to a foreign page")
	}
}

func TestAttachHonoursContext(t *testing.T) {
	fastPolling(t, time.Minute)
	p, _ := newFakeBrowser(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Attach(ctx, p, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestAttachScriptException(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	b.onRequest = func(r request) (string, bool) {
		if r.Method == "Runtime.evaluate" {
			return `{"result":{"type":"object"},"exceptionDetails":{"text":"Uncaught"}}`, true
		}
		return "", false
	}
	if c, err := Attach(ctxTimeout(t), p, []string{"boom()"}); err == nil {
		c.Close()
		t.Fatal("Attach ignored a script exception")
	}
}

func TestWriteTextExpression(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	hostile := "quo\"te back\\slash line sep  </script><!-- \x00 and 日本"
	if err := c.WriteText(hostile); err != nil {
		t.Fatal(err)
	}
	reqs := b.requests()
	last := reqs[len(reqs)-1]
	if last.Method != "Runtime.evaluate" || last.SessionID != "S-T1" {
		t.Fatalf("last request = %+v", last)
	}
	var params struct {
		Expression string `json:"expression"`
	}
	if err := json.Unmarshal(last.Params, &params); err != nil {
		t.Fatal(err)
	}
	lit, _ := json.Marshal(hostile)
	if want := "window.__wowifyRecv(" + string(lit) + ")"; params.Expression != want {
		t.Fatalf("expression = %q, want %q", params.Expression, want)
	}
	for _, bad := range []string{" ", " ", "</script>", "\x00"} {
		if strings.Contains(params.Expression, bad) {
			t.Fatalf("expression contains raw %q", bad)
		}
	}
}

func TestWriteTextReportsPageException(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	b.onRequest = func(r request) (string, bool) {
		if r.Method == "Runtime.evaluate" {
			return `{"result":{"type":"object"},"exceptionDetails":{"text":"Uncaught"}}`, true
		}
		return "", false
	}
	if err := c.WriteText("x"); err == nil {
		t.Fatal("WriteText ignored an exception")
	}
}

func TestReadTextDeliversInOrderAndDropsOversized(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)

	exact := strings.Repeat("e", maxPayload)
	b.emit(bindingEvent("S-T1", "__wowifySend", "one"))
	b.emit(bindingEvent("S-T1", "__wowifySend", strings.Repeat("x", maxPayload+1))) // dropped
	b.emit(bindingEvent("S-T1", "someOtherBinding", "other"))                       // dropped
	b.emit(bindingEvent("S-OTHER", "__wowifySend", "foreign session"))              // dropped
	b.emit(bindingEvent("S-T1", "__wowifySend", exact))
	b.emit(bindingEvent("S-T1", "__wowifySend", "two"))

	for i, want := range []string{"one", exact, "two"} {
		got, err := c.ReadTextIdle(5 * time.Second)
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if got != want {
			t.Fatalf("read %d = %.20q (len %d), want %.20q (len %d)", i, got, len(got), want, len(want))
		}
	}
	if got, err := c.ReadTextIdle(30 * time.Millisecond); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle read = %q, %v; want os.ErrDeadlineExceeded", got, err)
	}
}

func TestReadTextIdleZeroWaitsWithoutLimit(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	got := make(chan string, 1)
	go func() {
		s, err := c.ReadTextIdle(0)
		if err != nil {
			s = "ERR " + err.Error()
		}
		got <- s
	}()
	select {
	case s := <-got:
		t.Fatalf("returned early: %q", s)
	case <-time.After(60 * time.Millisecond):
	}
	b.emit(bindingEvent("S-T1", "__wowifySend", "late"))
	if s := <-got; s != "late" {
		t.Fatalf("got %q", s)
	}
}

func TestReadTextAfterCloseAndPipeEnd(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	b.emit(bindingEvent("S-T1", "__wowifySend", "queued"))
	waitFor(t, "queued message", func() bool { return len(c.in) == 1 })
	p.Close()
	// A message that arrived before the end is still delivered.
	if s, err := c.ReadTextIdle(time.Second); err != nil || s != "queued" {
		t.Fatalf("got %q, %v", s, err)
	}
	if _, err := c.ReadTextIdle(time.Second); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v, want the pipe's end", err)
	}
	if err := c.WriteText("x"); err == nil {
		t.Fatal("WriteText on an ended pipe succeeded")
	}
	c.Close()
	c.Close()
	if _, err := c.ReadTextIdle(time.Second); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseWakesReader(t *testing.T) {
	fastPolling(t, time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	res := make(chan error, 1)
	go func() {
		_, err := c.ReadTextIdle(0)
		res <- err
	}()
	time.Sleep(20 * time.Millisecond)
	c.Close()
	select {
	case err := <-res:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reader not woken")
	}
}

func TestReattachAfterTargetDestroyed(t *testing.T) {
	fastPolling(t, 5*time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p, "window.a=1")

	// Another target going away is not ours.
	b.emit(`{"method":"Target.targetDestroyed","params":{"targetId":"OTHER"}}`)
	// Ours goes away; a new page exists by the time the Conn looks again.
	b.setTargets(pageInfo("T2", pageURL))
	b.emit(`{"method":"Target.targetDestroyed","params":{"targetId":"T1"}}`)

	waitFor(t, "re-attach", func() bool { return b.count("Runtime.evaluate", "S-T2") == 1 })
	for _, m := range []string{"Runtime.enable", "Page.enable", "Runtime.addBinding", "Page.addScriptToEvaluateOnNewDocument"} {
		if b.count(m, "S-T2") != 1 {
			t.Fatalf("%s not sent for the new target: %v", m, b.methods())
		}
	}
	if err := c.WriteText("hi"); err != nil {
		t.Fatal(err)
	}
	if b.count("Runtime.evaluate", "S-T2") != 2 {
		t.Fatalf("WriteText did not use the new session: %v", b.methods())
	}
	// Messages of the old session are ignored, the new one's are delivered.
	b.emit(bindingEvent("S-T1", "__wowifySend", "stale"))
	b.emit(bindingEvent("S-T2", "__wowifySend", "fresh"))
	if s, err := c.ReadTextIdle(5 * time.Second); err != nil || s != "fresh" {
		t.Fatalf("got %q, %v", s, err)
	}
}

func TestReattachAfterDetach(t *testing.T) {
	fastPolling(t, 5*time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	b.setTargets(pageInfo("T2", pageURL))
	b.emit(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-T1","targetId":"T1"}}`)
	waitFor(t, "re-attach", func() bool { return b.count("Page.enable", "S-T2") == 1 })
	b.emit(bindingEvent("S-T2", "__wowifySend", "again"))
	if s, err := c.ReadTextIdle(5 * time.Second); err != nil || s != "again" {
		t.Fatalf("got %q, %v", s, err)
	}
}

func TestWriteTextWhileDetachedFails(t *testing.T) {
	fastPolling(t, 5*time.Second)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	b.setTargets() // nothing to find
	b.emit(`{"method":"Target.targetDestroyed","params":{"targetId":"T1"}}`)
	waitFor(t, "detach", func() bool { return b.count("Target.getTargets", "") >= 2 })
	var err error
	waitFor(t, "write to fail", func() bool {
		err = c.WriteText("x")
		return err != nil
	})
	if !errors.Is(err, ErrNotAttached) {
		t.Fatalf("err = %v", err)
	}
}

func TestReattachWhenPageIsCreatedLater(t *testing.T) {
	fastPolling(t, 30*time.Millisecond)
	p, b := newFakeBrowser(t)
	b.setTargets(pageInfo("T1", pageURL))
	c := attach(t, p)
	b.setTargets()
	b.emit(`{"method":"Target.targetDestroyed","params":{"targetId":"T1"}}`)
	// The search gives up after its limit and waits for a created target.
	time.Sleep(150 * time.Millisecond)
	b.emit(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"X","type":"page","url":"https://example.com/"}}}`)
	b.emit(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"T3","type":"service_worker","url":"` + pageURL + `"}}}`)
	b.emit(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"T3","type":"page","url":"` + pageURL + `"}}}`)
	waitFor(t, "attach to created page", func() bool { return b.count("Page.enable", "S-T3") == 1 })
	if b.count("Page.enable", "S-X") != 0 {
		t.Fatal("attached to a foreign page")
	}
	b.emit(bindingEvent("S-T3", "__wowifySend", "hello"))
	if s, err := c.ReadTextIdle(5 * time.Second); err != nil || s != "hello" {
		t.Fatalf("got %q, %v", s, err)
	}
}
