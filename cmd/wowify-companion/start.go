package main

import (
	"time"

	"github.com/wowify/wowify/companion/internal/config"
)

// shouldOpenOnStart reports whether the window opens by itself at launch: on
// the first run (no config file yet) and until the setup has been completed.
func shouldOpenOnStart(exists bool, c config.Config) bool {
	return !exists || !c.SetupDone
}

// waitForInstance calls try until it reports the single-instance lock held,
// pausing step between attempts, for at most wait in total. It is used after
// an update, when the previous process may still be exiting. wait of zero
// tries once. An error from try ends the wait at once.
func waitForInstance(try func() (bool, error), wait, step time.Duration, sleep func(time.Duration)) (bool, error) {
	var waited time.Duration
	for {
		held, err := try()
		if held || err != nil {
			return held, err
		}
		if waited >= wait {
			return false, nil
		}
		sleep(step)
		waited += step
	}
}

// signalWithRetry asks the running instance to open its window. The running
// instance creates its request event a moment after taking the lock, so a
// second launch retries for up to wait before giving up.
func signalWithRetry(signal func() bool, wait, step time.Duration, sleep func(time.Duration)) bool {
	var waited time.Duration
	for {
		if signal() {
			return true
		}
		if waited >= wait {
			return false
		}
		sleep(step)
		waited += step
	}
}
