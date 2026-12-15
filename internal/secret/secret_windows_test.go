//go:build windows

package secret

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestSystemRoundTrip(t *testing.T) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	name := "test-" + hex.EncodeToString(b[:])
	s := System()
	t.Cleanup(func() { _ = s.Delete(name) })

	if _, err := s.Get(name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get before Set: err = %v, want ErrNotFound", err)
	}
	for _, v := range []string{"a", "b"} {
		if err := s.Set(name, v); err != nil {
			t.Fatalf("Set(%q): %v", v, err)
		}
		if got, err := s.Get(name); err != nil || got != v {
			t.Fatalf("Get = %q, %v; want %q, nil", got, err, v)
		}
	}
	if err := s.Delete(name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: err = %v, want ErrNotFound", err)
	}
	if err := s.Delete(name); err != nil {
		t.Fatalf("Delete of absent name: %v", err)
	}
}

func TestSystemLongValue(t *testing.T) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	name := "test-" + hex.EncodeToString(b[:])
	s := System()
	t.Cleanup(func() { _ = s.Delete(name) })

	long := strings.Repeat("x", 2000)
	if err := s.Set(name, long); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, err := s.Get(name); err != nil || got != long {
		t.Fatalf("Get returned %d bytes, err %v; want the 2000 written", len(got), err)
	}
}

func TestSystemRefusesAValueOverTheLimit(t *testing.T) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "test-" + hex.EncodeToString(b)
	s := System()
	t.Cleanup(func() { _ = s.Delete(name) })
	if err := s.Set(name, strings.Repeat("x", MaxBytes)); err != nil {
		t.Fatalf("a value of exactly MaxBytes: %v", err)
	}
	if err := s.Set(name, strings.Repeat("x", MaxBytes+1)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("a value over MaxBytes: err = %v", err)
	}
	if v, err := s.Get(name); err != nil || len(v) != MaxBytes {
		t.Fatalf("the earlier value should stand: len %d, err %v", len(v), err)
	}
}
