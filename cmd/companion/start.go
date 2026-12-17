package main

import (
	"time"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/config"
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

// updatedNotice is the notification the new program shows once after an
// update: what changed, and what the user has to do for the addon to load.
func updatedNotice(version string, restartGame, addonUpdated bool) (title, text string) {
	title = brand.Name + " updated to " + version
	switch {
	case restartGame:
		text = "Restart the game to load the new addon files."
	case addonUpdated:
		text = "Type /reload in game to load the new addon."
	default:
		text = "You are on the latest version."
	}
	return title, text
}

// retryUntil calls try up to tries times, every wait, until it reports true or
// stop is closed. The first call is made at once.
func retryUntil(try func() bool, tries int, wait time.Duration, stop <-chan struct{}) {
	for range tries {
		select {
		case <-stop:
			return
		default:
		}
		if try() {
			return
		}
		select {
		case <-stop:
			return
		case <-time.After(wait):
		}
	}
}
