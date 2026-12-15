package spicetifycli

import (
	"context"
	"errors"
	"os/exec"
	"sync"
)

// maxOutput is how much of a program's combined output is kept.
const maxOutput = 16 << 10

// Runner runs the Spicetify program.
type Runner interface {
	// Run starts exe with args and waits for it. err is non-nil only when the
	// process could not be started or the context ended first; a non-zero
	// exit is reported through exit, not err.
	Run(ctx context.Context, exe string, args ...string) (out string, exit int, err error)
}

// NewRunner returns the real Runner. It starts the program by full path with
// no shell and no console window, keeps at most 16 KiB of its combined
// output, and never kills it: when the context ends it stops waiting and the
// program is left to finish on its own.
func NewRunner() Runner { return runner{} }

type runner struct{}

// cappedBuffer keeps the first maxOutput bytes and discards the rest without
// ever blocking or failing the writer.
type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := maxOutput - len(c.buf); room > 0 {
		c.buf = append(c.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.buf)
}

func (runner) Run(ctx context.Context, exe string, args ...string) (string, int, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	// Deliberately not CommandContext: an abandoned program must not be killed.
	cmd := exec.Command(exe, args...) //nolint:noctx
	out := &cappedBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return "", 0, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case werr := <-done:
		if ee, ok := errors.AsType[*exec.ExitError](werr); ok {
			return out.String(), ee.ExitCode(), nil
		}
		if werr != nil {
			return out.String(), 0, werr
		}
		return out.String(), 0, nil
	case <-ctx.Done():
		return out.String(), 0, ctx.Err()
	}
}
