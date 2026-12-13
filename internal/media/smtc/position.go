// Package smtc implements media.Player on top of the Windows System Media
// Transport Controls. This file and action.go are pure and build anywhere.
package smtc

import (
	"math"
	"time"
)

const (
	ticksPerSecond = 10_000_000
	// Ticks between the Windows epoch (1601-01-01) and the Unix epoch.
	windowsToUnixEpochTicks = 116444736000000000
)

// Position returns the playback position in milliseconds at now. pos is the
// position the session last reported and updated is when it reported it
// (zero when unknown). While playing, the time since the report is added;
// otherwise, or when updated is zero or in the future, pos is returned as is.
// The result is clamped to [0, end] (no upper clamp when end <= 0) and
// saturates at math.MaxUint32.
func Position(pos time.Duration, updated, now time.Time, playing bool, end time.Duration) uint32 {
	p := pos
	if playing && !updated.IsZero() && now.After(updated) {
		delta := now.Sub(updated)
		if p > math.MaxInt64-delta {
			p = math.MaxInt64
		} else {
			p += delta
		}
	}
	if p < 0 {
		p = 0
	}
	if end > 0 && p > end {
		p = end
	}
	ms := int64(p / time.Millisecond)
	if ms > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(ms)
}

// TicksToDuration converts a Windows TimeSpan (100 ns ticks) to a Duration.
func TicksToDuration(ticks int64) time.Duration {
	return time.Duration(ticks) * 100 * time.Nanosecond
}

// FiletimeTicksToTime converts a Windows DateTime (100 ns ticks since
// 1601-01-01 UTC) to a time.Time. Values that are not after the Unix epoch
// mean "never reported" and map to the zero time. The epoch offset is removed
// in tick units first, because ticks*100 overflows int64.
func FiletimeTicksToTime(ticks int64) time.Time {
	unixTicks := ticks - windowsToUnixEpochTicks
	if unixTicks <= 0 {
		return time.Time{}
	}
	return time.Unix(unixTicks/ticksPerSecond, (unixTicks%ticksPerSecond)*100).UTC()
}
