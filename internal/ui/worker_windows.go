//go:build windows

package ui

// The job queue between the page and the model: requests from the page are
// queued and answered by one worker, long modal actions run beside it, and
// replies go back to the window thread.

import (
	"encoding/json"
	"sync/atomic"
)

// submit queues one request from the page.
func (w *window) submit(raw []byte) {
	if len(raw) > maxRequest {
		w.reply([]byte(badRequest))
		return
	}
	var id struct {
		ID     json.RawMessage `json:"id"`
		Action string          `json:"action"`
	}
	if json.Unmarshal(raw, &id) != nil || !isNumber(id.ID) {
		id.ID = nil
	}
	j := job{id: id.ID, run: func() []byte { return Handle(w.model, raw) }}
	w.dispatch(j, modalActions[id.Action])
}

// modalActions are the actions that block until the user answers a dialog. They
// run beside the worker so the page's polls are still answered meanwhile.
var modalActions = map[string]bool{"pickFolder": true}

// modalBusy says a modal action (a dialog) is running. It belongs to the
// process, not to a window: a dialog can outlive the window that opened it,
// and a reopened window must not start a second one.
var modalBusy atomic.Bool

// dispatch sends a job to the worker, or, when it is modal, to its own
// goroutine. Only one modal job runs at a time; another is answered "busy".
func (w *window) dispatch(j job, modal bool) {
	if !modal {
		w.enqueue(j)
		return
	}
	if !modalBusy.CompareAndSwap(false, true) {
		w.replyBusy(j)
		return
	}
	// The goroutine ends when the model's action returns; a reply after the
	// window has closed is dropped by reply.
	// The slot is free before the answer goes out, so a page that asks again the
	// moment it hears back is not told "busy".
	go func() {
		b := j.safely()
		modalBusy.Store(false)
		if b != nil {
			w.reply(b)
		}
	}()
}

// job is one piece of work for the model. id is the request id to answer with
// when the job panics; it is empty for jobs the page is not waiting on.
type job struct {
	id  json.RawMessage
	run func() []byte
}

func (w *window) enqueue(j job) {
	select {
	case w.jobs <- j:
	default:
		w.replyBusy(j)
	}
}

// replyBusy answers a request that could not be accepted right now.
func (w *window) replyBusy(j job) {
	id := "0"
	if len(j.id) > 0 {
		id = string(j.id)
	}
	w.reply([]byte(`{"id":` + id + `,"ok":false,"error":"busy"}`))
}

// switchPage asks the model for a page and pushes the result to the page.
func (w *window) switchPage(page string) {
	if page == "" {
		return
	}
	arg, _ := json.Marshal(page)
	w.enqueue(job{run: func() []byte {
		_ = w.model.Do("showPage", arg) // an unknown page name is the model's to refuse
		return push(w.model)
	}})
}

// work runs the model's side of the bridge, one request at a time.
func (w *window) work() {
	for {
		select {
		case j := <-w.jobs:
			if b := j.safely(); b != nil {
				w.reply(b)
			}
		case <-w.quit:
			return
		}
	}
}

// safely runs the job. A panic in the model must not take the process down: it
// becomes an error reply when the page is waiting for one, and nothing when not.
func (j job) safely() (out []byte) {
	defer func() {
		if recover() != nil {
			out = nil
			if len(j.id) > 0 {
				out = []byte(`{"id":` + string(j.id) + `,"ok":false,"error":"Something went wrong."}`)
			}
		}
	}()
	return j.run()
}

// reply hands a message to the window thread, which posts it to the page.
func (w *window) reply(b []byte) {
	if w.closing.Load() {
		return
	}
	select {
	case w.out <- b:
		if h := w.hwnd.Load(); h != 0 {
			pPostMessageW.Call(h, wmOut, 0, 0)
		}
	default:
	}
}
