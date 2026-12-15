// Package secret keeps small secrets, such as a login token, out of the
// settings file. On Windows they live in the Credential Manager.
package secret

import (
	"errors"
	"sync"
)

// ErrNotFound is returned by Get when no secret has that name.
var ErrNotFound = errors.New("secret: not found")

// MaxBytes is the longest value a Store holds, in bytes: the limit of the
// Windows credential manager, kept by every Store so they behave alike.
const MaxBytes = 2560

// ErrTooLong is returned by Set for a value longer than MaxBytes.
var ErrTooLong = errors.New("secret: value too long")

// Store holds named secrets.
type Store interface {
	// Get returns the secret, or ErrNotFound when there is none.
	Get(name string) (string, error)
	// Set stores the secret, replacing any earlier value. A value longer than
	// MaxBytes is refused with ErrTooLong and nothing is stored.
	Set(name, value string) error
	// Delete removes the secret. A name that is not stored is not an error.
	Delete(name string) error
}

type memory struct {
	mu sync.Mutex
	m  map[string]string
}

// NewMemory returns a Store that keeps secrets in memory only, for tests.
func NewMemory() Store {
	return &memory{m: map[string]string{}}
}

func (s *memory) Get(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[name]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (s *memory) Set(name, value string) error {
	if len(value) > MaxBytes {
		return ErrTooLong
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[name] = value
	return nil
}

func (s *memory) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	return nil
}
