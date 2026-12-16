package main

import "github.com/wowify/wowify/companion/internal/config"

// migrateAutoUpdate carries a player who had updating by itself on into the
// per-part switches, once: both addon switches come on, and the file then holds
// both keys, so the next start finds the choice made. If the save fails nothing
// changes and the next start tries again. A settings file that cannot be read
// migrates nothing, so the switches stay off, and is logged once.
func migrateAutoUpdate(store *config.Store, path string, logf func(string, ...any)) {
	next, changed, err := config.MigrateAutoUpdate(path, store.Get())
	if err != nil {
		logf("main: the automatic update switches stay off: %v", err)
		return
	}
	if !changed {
		return
	}
	if _, err := store.Update(func(c *config.Config) {
		c.AutoUpdateAddon, c.AutoUpdateFullPlayer = next.AutoUpdateAddon, next.AutoUpdateFullPlayer
	}); err != nil {
		logf("main: could not save the automatic update settings: %v", err)
	}
}
