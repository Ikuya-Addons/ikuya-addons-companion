package config

import (
	"sync"
	"sync/atomic"
)

// Store holds the current Config and persists changes made through Update.
// It is safe for concurrent use. Get never blocks: it reads an immutable
// snapshot, so a slow save in Update does not delay readers.
type Store struct {
	mu      sync.Mutex // serialises Update; Get never takes it
	path    string
	save    func(path string, c Config) error
	current atomic.Pointer[Config]
}

// NewStore returns a Store that saves to path and starts from c.
func NewStore(path string, c Config) *Store {
	c.Appearance = NormalAppearance(c.Appearance)
	c.SpotifyFollow = NormalFollow(c.SpotifyFollow)
	s := &Store{path: path, save: Save}
	s.current.Store(&c)
	return s
}

// Get returns a copy of the current configuration.
func (s *Store) Get() Config {
	return *s.current.Load()
}

// Update applies fn to a copy of the current configuration, normalises it,
// saves it and returns the new value. If the save fails, the stored value is
// unchanged and the error is returned together with the unchanged value.
// Updates run one at a time; fn may call Get but must not call Update.
func (s *Store) Update(fn func(*Config)) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.current.Load()
	next := *cur
	fn(&next)
	next.Appearance = NormalAppearance(next.Appearance)
	next.SpotifyFollow = NormalFollow(next.SpotifyFollow)
	if err := s.save(s.path, next); err != nil {
		return *cur, err
	}
	s.current.Store(&next)
	return next, nil
}
