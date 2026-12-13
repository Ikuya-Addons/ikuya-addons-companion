package spicetify

import (
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// countingRand returns bytes that differ on every read, so successive codes
// and tokens are different and the tests are repeatable.
type countingRand struct{ n byte }

func (r *countingRand) Read(p []byte) (int, error) {
	for i := range p {
		r.n += 7
		p[i] = r.n
	}
	return len(p), nil
}

type failingRand struct{}

func (failingRand) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func newTestPairing() (*Pairing, *fakeClock) {
	clk := newFakeClock()
	return NewPairing(clk.Now, &countingRand{}), clk
}

func TestCodeShape(t *testing.T) {
	p, _ := newTestPairing()
	code := p.Code()
	if len(code) != 6 {
		t.Fatalf("code %q is not 6 characters", code)
	}
	for _, r := range code {
		if !strings.ContainsRune(pairingAlphabet, r) {
			t.Fatalf("code %q has %q outside the alphabet", code, r)
		}
	}
	if p.Code() != code {
		t.Fatal("code changed without cause")
	}
	if strings.ContainsAny(pairingAlphabet, "IO01") {
		t.Fatal("alphabet has look-alike characters")
	}
}

func TestCodeExpires(t *testing.T) {
	p, clk := newTestPairing()
	first := p.Code()
	clk.Advance(10*time.Minute - time.Second)
	if p.Code() != first {
		t.Fatal("code replaced before it expired")
	}
	clk.Advance(time.Second)
	if p.Code() == first {
		t.Fatal("code not replaced after 10 minutes")
	}
}

func TestExpiredCodeIsWrong(t *testing.T) {
	p, clk := newTestPairing()
	old := p.Code()
	clk.Advance(11 * time.Minute)
	if _, ok, _ := p.TryCode(old); ok {
		t.Fatal("expired code accepted")
	}
}

func TestTryCodeSuccess(t *testing.T) {
	p, _ := newTestPairing()
	code := p.Code()
	token, ok, retry := p.TryCode(strings.ToLower(" " + code + " "))
	if !ok || retry != 0 {
		t.Fatalf("TryCode = %q %v %v", token, ok, retry)
	}
	if raw, err := hex.DecodeString(token); err != nil || len(raw) != 32 {
		t.Fatalf("token %q is not 32 bytes of hex", token)
	}
	if p.Code() == code {
		t.Fatal("code survived being used")
	}
	if _, ok, _ := p.TryCode(code); ok {
		t.Fatal("used code accepted twice")
	}
}

func TestFiveWrongTriesReplaceCode(t *testing.T) {
	p, clk := newTestPairing()
	code := p.Code()
	for i := range 4 {
		if _, ok, _ := p.TryCode("AAAAAA"); ok {
			t.Fatal("wrong code accepted")
		}
		clk.Advance(time.Minute)
		if p.Code() != code {
			t.Fatalf("code replaced after %d wrong tries", i+1)
		}
	}
	p.TryCode("AAAAAA")
	if p.Code() == code {
		t.Fatal("code not replaced after the fifth wrong try")
	}
}

func TestBackoff(t *testing.T) {
	p, clk := newTestPairing()
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	for i, w := range want {
		_, ok, retry := p.TryCode("AAAAAA")
		if ok || retry != w*time.Second {
			t.Fatalf("try %d: ok=%v retry=%v, want %v", i+1, ok, retry, w*time.Second)
		}
		clk.Advance(retry)
	}
}

func TestEarlyAttemptNotCounted(t *testing.T) {
	p, clk := newTestPairing()
	code := p.Code()
	_, _, retry := p.TryCode("AAAAAA") // 1 s
	// Four early attempts, right code included, are refused and change nothing.
	for range 4 {
		if _, ok, r := p.TryCode(code); ok || r <= 0 || r > retry {
			t.Fatalf("early attempt: ok=%v retry=%v", ok, r)
		}
	}
	if p.Code() != code {
		t.Fatal("early attempts used up the code")
	}
	clk.Advance(retry)
	if _, ok, _ := p.TryCode(code); !ok {
		t.Fatal("right code refused after the delay")
	}
}

func TestBackoffResetsOnSuccess(t *testing.T) {
	p, clk := newTestPairing()
	_, _, r := p.TryCode("AAAAAA")
	clk.Advance(r)
	_, _, r = p.TryCode("AAAAAA") // 2 s
	clk.Advance(r)
	if _, ok, _ := p.TryCode(p.Code()); !ok {
		t.Fatal("right code refused")
	}
	if _, _, r := p.TryCode("AAAAAA"); r != time.Second {
		t.Fatalf("delay after a success = %v, want 1s", r)
	}
}

func TestTokenHash(t *testing.T) {
	p, _ := newTestPairing()
	h := p.HashToken("secret")
	if len(h) != 64 || h != HashToken("secret") || h == HashToken("secrft") {
		t.Fatalf("hash %q", h)
	}
	// SHA-256 of "abc", a published vector.
	if got := HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("HashToken(abc) = %s", got)
	}
	if !p.CheckToken("secret", h) || !p.CheckToken("secret", strings.ToUpper(h)) {
		t.Fatal("right token refused")
	}
	for _, c := range []struct{ token, hash string }{
		{"wrong", h}, {"", h}, {"secret", ""}, {"", ""}, {"secret", "abc"},
	} {
		if p.CheckToken(c.token, c.hash) {
			t.Fatalf("CheckToken(%q, %q) accepted", c.token, c.hash)
		}
	}
}

func TestRandomFailure(t *testing.T) {
	p := NewPairing(time.Now, failingRand{})
	if p.Code() != "" {
		t.Fatal("code made without entropy")
	}
	if _, ok, _ := p.TryCode(""); ok {
		t.Fatal("empty code accepted")
	}
}
