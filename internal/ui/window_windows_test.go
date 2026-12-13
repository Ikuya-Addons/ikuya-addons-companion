//go:build windows

package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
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
