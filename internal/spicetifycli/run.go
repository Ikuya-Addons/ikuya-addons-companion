package spicetifycli

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// maxOutput is how much of a program's combined output is kept.
const maxOutput = 16 << 10

// Runner runs the Spicetify program. exe must be an absolute path.
type Runner interface {
	// Run starts exe with args and waits for it. When the context ends first,
	// the program itself (not anything it started) is killed and Run returns
	// the context's error. err is non-nil only when the program could not be
	// started or the context ended first; a non-zero exit is reported
	// through exit, not err.
	Run(ctx context.Context, exe string, args ...string) (out string, exit int, err error)
	// RunToEnd is Run for programs that must never be killed (the ones that
	// change the Spotify app): when the context ends it only stops waiting
	// and the program is left to finish on its own.
	RunToEnd(ctx context.Context, exe string, args ...string) (out string, exit int, err error)
}

// NewRunner returns the real Runner. It starts the program by full path with
// no shell and no console window and keeps at most 16 KiB of its combined
// output.
func NewRunner() Runner { return runner{} }

// waitDelay is how long to wait for a program's output pipes to close after
// the program has exited: apply and restore start Spotify, which can inherit
// them.
const waitDelay = 2 * time.Second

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
	return run(ctx, true, exe, args)
}

func (runner) RunToEnd(ctx context.Context, exe string, args ...string) (string, int, error) {
	return run(ctx, false, exe, args)
}

func run(ctx context.Context, kill bool, exe string, args []string) (string, int, error) {
	if !filepath.IsAbs(exe) {
		return "", 0, errors.New("the program must be started by its full path")
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	// Deliberately not CommandContext: the context is handled below, and a
	// program that must not be killed is only abandoned.
	cmd := exec.Command(exe, args...) //nolint:noctx
	out := &cappedBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = waitDelay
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
		if werr != nil && !errors.Is(werr, exec.ErrWaitDelay) {
			return out.String(), 0, werr
		}
		// ErrWaitDelay: the program exited normally and something it started
		// kept the pipes open.
		return out.String(), cmd.ProcessState.ExitCode(), nil
	case <-ctx.Done():
		if kill {
			_ = cmd.Process.Kill()
			killedErr := <-done // the kill itself is the expected end
			_ = killedErr
		}
		return out.String(), 0, ctx.Err()
	}
}
