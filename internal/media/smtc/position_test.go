package smtc

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func TestPositionExtrapolatesWhilePlaying(t *testing.T) {
	got := Position(10*time.Second, t0, t0.Add(3*time.Second), true, 200*time.Second)
	if got != 13000 {
		t.Fatalf("got %d, want 13000", got)
	}
}

func TestPositionFrozenWhenPaused(t *testing.T) {
	got := Position(10*time.Second, t0, t0.Add(30*time.Second), false, 200*time.Second)
	if got != 10000 {
		t.Fatalf("got %d, want 10000", got)
	}
}

func TestPositionClampedToEnd(t *testing.T) {
	got := Position(190*time.Second, t0, t0.Add(60*time.Second), true, 200*time.Second)
	if got != 200000 {
		t.Fatalf("got %d, want 200000", got)
	}
	// End unknown: no upper clamp.
	got = Position(190*time.Second, t0, t0.Add(60*time.Second), true, 0)
	if got != 250000 {
		t.Fatalf("got %d, want 250000", got)
	}
}

func TestPositionStaleUpdateBeforeEpoch(t *testing.T) {
	got := Position(42*time.Second, time.Time{}, t0, true, 200*time.Second)
	if got != 42000 {
		t.Fatalf("got %d, want raw 42000", got)
	}
}

func TestPositionNowBeforeUpdatedDoesNotRewind(t *testing.T) {
	got := Position(10*time.Second, t0, t0.Add(-5*time.Second), true, 0)
	if got != 10000 {
		t.Fatalf("got %d, want 10000", got)
	}
}

func TestPositionClampsNegativeAndSaturates(t *testing.T) {
	if got := Position(-5*time.Second, t0, t0, false, 0); got != 0 {
		t.Fatalf("negative: got %d, want 0", got)
	}
	if got := Position(time.Duration(math.MaxInt64), t0, t0, false, 0); got != math.MaxUint32 {
		t.Fatalf("saturate: got %d, want MaxUint32", got)
	}
}

func TestFiletimeTicksToTime(t *testing.T) {
	if got := FiletimeTicksToTime(0); !got.IsZero() {
		t.Fatalf("0 ticks: got %v, want zero time", got)
	}
	want := time.Date(2026, 12, 12, 10, 0, 0, 500, time.UTC)
	ticks := (want.Unix()*10_000_000 + 5) + 116444736000000000
	if got := FiletimeTicksToTime(ticks); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// A pre-1970 value must not be mistaken for a real update time.
	if got := FiletimeTicksToTime(1_000_000); !got.IsZero() {
		t.Fatalf("pre-epoch: got %v, want zero time", got)
	}
}

func TestTicksToDuration(t *testing.T) {
	if got := TicksToDuration(15_000_000); got != 1500*time.Millisecond {
		t.Fatalf("got %v", got)
	}
}
