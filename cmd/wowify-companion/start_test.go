package main

import (
	"errors"
	"testing"
	"time"

	"github.com/wowify/wowify/companion/internal/config"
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
