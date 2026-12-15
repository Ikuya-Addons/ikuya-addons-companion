package spotifyapi

import (
	"context"
	"errors"
	"time"
)

// maxQueuedCommands bounds the commands waiting for the worker.
const maxQueuedCommands = 16

var errFeedClosed = errors.New("spotify: the connection is closed")

// command is one call that acts on playback, waiting to be sent.
type command struct {
	name    string
	timeout time.Duration
	run     func(ctx context.Context) error
}

// replaceable commands are the ones a slider sends many of: a queued one that
// has not started is dropped when a newer one of the same name arrives.
func replaceable(name string) bool { return name == "setVolume" || name == "seek" }

// enqueue hands a command to the worker. It never waits for the network. It
// refuses with ErrRateLimited when sixteen are already waiting.
func (f *Feed) enqueue(name string, timeout time.Duration, run func(ctx context.Context) error) error {
	f.cmdMu.Lock()
	if f.cmdClosed {
		f.cmdMu.Unlock()
		return errFeedClosed
	}
	if replaceable(name) {
		f.cmdQ = filterCommands(f.cmdQ, name)
	}
	if len(f.cmdQ) >= maxQueuedCommands {
		f.cmdMu.Unlock()
		return ErrRateLimited
	}
	f.cmdQ = append(f.cmdQ, &command{name: name, timeout: timeout, run: run})
	f.cmdMu.Unlock()
	select {
	case f.cmdWake <- struct{}{}:
	default:
	}
	return nil
}

func filterCommands(q []*command, name string) []*command {
	out := q[:0]
	for _, c := range q {
		if c.name != name {
			out = append(out, c)
		}
	}
	clear(q[len(out):])
	return out
}

// nextCommand takes the oldest waiting command and marks it running; nil when none
// waits.
func (f *Feed) nextCommand() *command {
	f.cmdMu.Lock()
	defer f.cmdMu.Unlock()
	if f.cmdClosed || len(f.cmdQ) == 0 {
		return nil
	}
	c := f.cmdQ[0]
	f.cmdQ[0] = nil
	f.cmdQ = f.cmdQ[1:]
	f.cmdRunning = true
	return c
}

// commandWorker sends the commands one at a time, in the order they were given.
func (f *Feed) commandWorker() {
	defer close(f.cmdDone)
	for {
		select {
		case <-f.ctx.Done():
			return
		case <-f.cmdWake:
		}
		for {
			c := f.nextCommand()
			if c == nil {
				break
			}
			f.runCommand(c)
			f.cmdMu.Lock()
			f.cmdRunning = false
			f.cmdMu.Unlock()
		}
	}
}

// runCommand sends one command. After a success the state is read twice, soon
// after and a second later. After a failure the screen is made to go back to
// what Spotify has: a fatal error is recorded, whatever the command stood in
// for is forgotten, and the state is read at once; the game asks for the result
// whether or not it differs from the last one pushed.
func (f *Feed) runCommand(c *command) {
	ctx, cancel := context.WithTimeout(f.ctx, c.timeout)
	err := c.run(ctx)
	cancel()
	if f.ctx.Err() != nil {
		return
	}
	if err == nil {
		f.afterCommand()
		return
	}
	f.markFatal(err)
	f.o.Source.Touch()
	f.Nudge()
}

// stopCommands refuses new commands and drops the ones that have not started.
func (f *Feed) stopCommands() {
	f.cmdMu.Lock()
	f.cmdClosed = true
	clear(f.cmdQ)
	f.cmdQ = nil
	f.cmdMu.Unlock()
}
