//go:build windows

package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

type panicModel struct{ fakeModel }

func (p *panicModel) Do(action string, arg json.RawMessage) error {
	if action == "boom" {
		panic("model failure")
	}
	return p.fakeModel.Do(action, arg)
}

// The worker must survive a panicking job, answer the request that caused it,
// and keep serving the ones after it. No window is needed: with no handle,
// replies just queue.
func TestWorkerSurvivesPanics(t *testing.T) {
	w := &window{
		jobs: make(chan job, 8),
		out:  make(chan []byte, 8),
		quit: make(chan struct{}),
	}
	w.model = &panicModel{}
	done := make(chan struct{})
	go func() { w.work(); close(done) }()

	w.enqueue(job{run: func() []byte { panic("push failure") }}) // no reply expected
	w.submit([]byte(`{"id":5,"action":"boom"}`))                 // Handle itself recovers this one
	w.enqueue(job{id: json.RawMessage("9"), run: func() []byte { panic("late failure") }})
	w.submit([]byte(`{"id":6,"action":"snapshot"}`))

	var got []string
	for len(got) < 3 {
		select {
		case b := <-w.out:
			got = append(got, string(b))
		case <-time.After(3 * time.Second):
			t.Fatalf("replies so far: %v", got)
		}
	}
	if !strings.Contains(got[1], `"id":9`) || !strings.Contains(got[1], `"ok":false`) {
		t.Errorf("panicking job got %s", got[1])
	}
	if !strings.Contains(got[2], `"id":6`) || !strings.Contains(got[2], `"ok":true`) {
		t.Errorf("job after a panic got %s", got[2])
	}
	close(w.quit)
	<-done
}

// A full queue answers with the request's own id, so the page can match it.
func TestBusyReplyCarriesID(t *testing.T) {
	w := &window{jobs: make(chan job), out: make(chan []byte, 2), quit: make(chan struct{})}
	w.model = &fakeModel{}
	w.submit([]byte(`{"id":42,"action":"snapshot"}`))
	w.submit([]byte(`{"action":"snapshot"}`))
	if got := string(<-w.out); !strings.Contains(got, `"id":42`) || !strings.Contains(got, "busy") {
		t.Errorf("busy reply = %s", got)
	}
	if got := string(<-w.out); !strings.Contains(got, `"id":0`) {
		t.Errorf("busy reply without id = %s", got)
	}
}

// blockingModel holds the folder picker open until release is closed.
type blockingModel struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingModel) Snapshot() any { return fakeSnap{Headline: "x"} }

func (b *blockingModel) Do(action string, _ json.RawMessage) error {
	if action == "pickFolder" {
		b.entered <- struct{}{}
		<-b.release
	}
	return nil
}

func nextReply(t *testing.T, w *window) string {
	t.Helper()
	select {
	case b := <-w.out:
		return string(b)
	case <-time.After(3 * time.Second):
		t.Fatal("no reply")
		return ""
	}
}

// A folder dialog that is open must not hold up the page's polls, and a second
// dialog must not open beside the first.
func TestModalActionDoesNotBlockWorker(t *testing.T) {
	w := &window{jobs: make(chan job, 8), out: make(chan []byte, 8), quit: make(chan struct{})}
	m := &blockingModel{entered: make(chan struct{}, 2), release: make(chan struct{})}
	w.model = m
	done := make(chan struct{})
	go func() { w.work(); close(done) }()

	w.submit([]byte(`{"id":1,"action":"pickFolder"}`))
	<-m.entered

	w.submit([]byte(`{"id":2,"action":"snapshot"}`))
	if got := nextReply(t, w); !strings.Contains(got, `"id":2`) || !strings.Contains(got, `"ok":true`) {
		t.Errorf("poll while the dialog is open got %s", got)
	}

	w.submit([]byte(`{"id":3,"action":"pickFolder"}`))
	if got := nextReply(t, w); !strings.Contains(got, `"id":3`) || !strings.Contains(got, "busy") {
		t.Errorf("second dialog got %s", got)
	}
	select {
	case <-m.entered:
		t.Error("a second folder dialog was opened")
	default:
	}

	close(m.release)
	if got := nextReply(t, w); !strings.Contains(got, `"id":1`) || !strings.Contains(got, `"ok":true`) {
		t.Errorf("dialog reply = %s", got)
	}

	// The slot is free again once the dialog has closed.
	w.submit([]byte(`{"id":4,"action":"pickFolder"}`))
	<-m.entered
	if got := nextReply(t, w); !strings.Contains(got, `"id":4`) {
		t.Errorf("later dialog reply = %s", got)
	}
	close(w.quit)
	<-done
}

// A panic inside a modal action still answers the request and frees the slot.
func TestModalActionPanicFreesSlot(t *testing.T) {
	w := &window{jobs: make(chan job, 8), out: make(chan []byte, 8), quit: make(chan struct{})}
	w.dispatch(job{id: json.RawMessage("7"), run: func() []byte { panic("dialog failure") }}, true)
	if got := nextReply(t, w); !strings.Contains(got, `"id":7`) || !strings.Contains(got, `"ok":false`) {
		t.Errorf("panicking dialog got %s", got)
	}
	w.dispatch(job{id: json.RawMessage("8"), run: func() []byte { return []byte(`{"id":8}`) }}, true)
	if got := nextReply(t, w); got != `{"id":8}` {
		t.Errorf("after a panic: %s", got)
	}
}

// The window's title is the program's display name, from the one place.
func TestWindowTitleIsTheProgramName(t *testing.T) {
	if title != brand.Name {
		t.Errorf("title = %q, want %q", title, brand.Name)
	}
}
