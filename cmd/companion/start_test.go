package main

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
)

func TestShouldOpenOnStart(t *testing.T) {
	cases := []struct {
		exists bool
		c      config.Config
		want   bool
	}{
		{false, config.Config{}, true},
		{false, config.Config{SetupDone: true}, true},
		{true, config.Config{}, true},
		{true, config.Config{SetupDone: true}, false},
	}
	for _, c := range cases {
		if got := shouldOpenOnStart(c.exists, c.c); got != c.want {
			t.Errorf("exists=%v %+v: got %v want %v", c.exists, c.c, got, c.want)
		}
	}
}

func TestWaitForInstanceStopsAtOnce(t *testing.T) {
	calls := 0
	held, err := waitForInstance(func() (bool, error) { calls++; return true, nil }, 5*time.Second, 100*time.Millisecond, func(time.Duration) { t.Fatal("slept") })
	if !held || err != nil || calls != 1 {
		t.Fatalf("held=%v err=%v calls=%d", held, err, calls)
	}
}

func TestWaitForInstanceRetriesUntilFree(t *testing.T) {
	calls := 0
	var slept time.Duration
	held, err := waitForInstance(func() (bool, error) { calls++; return calls == 4, nil }, 5*time.Second, 100*time.Millisecond, func(d time.Duration) { slept += d })
	if !held || err != nil || calls != 4 || slept != 300*time.Millisecond {
		t.Fatalf("held=%v err=%v calls=%d slept=%v", held, err, calls, slept)
	}
}

func TestWaitForInstanceGivesUpAfterTheWait(t *testing.T) {
	calls := 0
	var slept time.Duration
	held, err := waitForInstance(func() (bool, error) { calls++; return false, nil }, 5*time.Second, 100*time.Millisecond, func(d time.Duration) { slept += d })
	if held || err != nil || slept != 5*time.Second || calls != 51 {
		t.Fatalf("held=%v err=%v calls=%d slept=%v", held, err, calls, slept)
	}
}

func TestWaitForInstanceWithoutWaitTriesOnce(t *testing.T) {
	calls := 0
	held, _ := waitForInstance(func() (bool, error) { calls++; return false, nil }, 0, 100*time.Millisecond, func(time.Duration) { t.Fatal("slept") })
	if held || calls != 1 {
		t.Fatalf("held=%v calls=%d", held, calls)
	}
}

func TestWaitForInstanceReportsAnError(t *testing.T) {
	boom := errors.New("boom")
	held, err := waitForInstance(func() (bool, error) { return false, boom }, 5*time.Second, 100*time.Millisecond, func(time.Duration) { t.Fatal("slept") })
	if held || !errors.Is(err, boom) {
		t.Fatalf("held=%v err=%v", held, err)
	}
}

func TestSignalWithRetry(t *testing.T) {
	calls := 0
	var slept time.Duration
	ok := signalWithRetry(func() bool { calls++; return calls == 3 }, time.Second, 100*time.Millisecond, func(d time.Duration) { slept += d })
	if !ok || calls != 3 || slept != 200*time.Millisecond {
		t.Fatalf("ok=%v calls=%d slept=%v", ok, calls, slept)
	}
	calls, slept = 0, 0
	ok = signalWithRetry(func() bool { calls++; return false }, time.Second, 100*time.Millisecond, func(d time.Duration) { slept += d })
	if ok || slept != time.Second || calls != 11 {
		t.Fatalf("ok=%v calls=%d slept=%v", ok, calls, slept)
	}
}

func TestUpdatedNotice(t *testing.T) {
	cases := []struct {
		restart, addon bool
		text           string
	}{
		{true, true, "Restart the game to load the new addon files."},
		{true, false, "Restart the game to load the new addon files."},
		{false, true, "Type /reload in game to load the new addon."},
		{false, false, "You are on the latest version."},
	}
	for _, c := range cases {
		title, text := updatedNotice("1.2.3", c.restart, c.addon)
		if title != "Ikuya Addons Companion updated to 1.2.3" || text != c.text {
			t.Errorf("restart=%v addon=%v: %q / %q", c.restart, c.addon, title, text)
		}
	}
}

func TestRetryUntilStopsAtSuccess(t *testing.T) {
	calls := 0
	retryUntil(func() bool { calls++; return calls == 3 }, 10, time.Millisecond, make(chan struct{}))
	if calls != 3 {
		t.Errorf("calls = %d", calls)
	}
}

func TestRetryUntilGivesUp(t *testing.T) {
	calls := 0
	retryUntil(func() bool { calls++; return false }, 4, time.Millisecond, make(chan struct{}))
	if calls != 4 {
		t.Errorf("calls = %d", calls)
	}
}

func TestRetryUntilStopsOnQuit(t *testing.T) {
	var calls atomic.Int32
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		retryUntil(func() bool { calls.Add(1); return false }, 1000, time.Hour, stop)
		close(done)
	}()
	close(stop)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("did not stop")
	}
	if calls.Load() > 1 {
		t.Errorf("calls = %d", calls.Load())
	}
}
