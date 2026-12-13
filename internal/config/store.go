package config

import "sync"

// Store holds the current Config and persists changes made through Update.
// It is safe for concurrent use.
type Store struct {
	mu      sync.Mutex
	path    string
	current Config
}

// NewStore returns a Store that saves to path and starts from c.
func NewStore(path string, c Config) *Store {
	c.Appearance = NormalAppearance(c.Appearance)
	return &Store{path: path, current: c}
}

// Get returns the current configuration.
func (s *Store) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// Update applies fn to a copy of the current configuration, normalises it,
// saves it and returns the new value. If the save fails, the stored value is
// unchanged and the error is returned together with the unchanged value.
// fn runs with the store locked: it must not call Get or Update.
func (s *Store) Update(fn func(*Config)) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.current
	fn(&next)
	next.Appearance = NormalAppearance(next.Appearance)
	if err := Save(s.path, next); err != nil {
		return s.current, err
	}
	s.current = next
	return next, nil
}
