package spicetify

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"strings"
	"sync"
	"time"
)

const (
	// 32 symbols, so one random byte masked to five bits picks one evenly.
	// I, O, 0 and 1 are left out: they are read wrongly off a screen.
	pairingAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	codeLength      = 6
	codeLifetime    = 10 * time.Minute
	maxWrongTries   = 5
	minBackoff      = time.Second
	maxBackoff      = 30 * time.Second
	tokenBytes      = 32
)

// Pairing issues the short code the user types into the extension and turns a
// correct one into a long-lived token. It holds no I/O besides its random
// source and no timers: the clock is injected and every method is safe for
// concurrent use.
type Pairing struct {
	now  func() time.Time
	rand io.Reader

	mu        sync.Mutex
	code      string
	expires   time.Time
	wrong     int       // wrong tries against the current code
	failures  int       // wrong tries since the last success, for the backoff
	notBefore time.Time // no code attempt is looked at before this
}

// NewPairing returns a Pairing reading randomness from rand.
func NewPairing(now func() time.Time, rand io.Reader) *Pairing {
	return &Pairing{now: now, rand: rand}
}

// Code returns the current pairing code, replacing it first when it has
// expired. It is empty only when the random source failed.
func (p *Pairing) Code() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensureLocked()
	return p.code
}

// Renew discards the current code and makes a new one.
func (p *Pairing) Renew() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.renewLocked()
}

func (p *Pairing) ensureLocked() {
	if p.code == "" || !p.now().Before(p.expires) {
		p.renewLocked()
	}
}

func (p *Pairing) renewLocked() {
	p.wrong = 0
	p.code = ""
	p.expires = time.Time{}
	var b [codeLength]byte
	if _, err := io.ReadFull(p.rand, b[:]); err != nil {
		return
	}
	for i := range b {
		b[i] = pairingAlphabet[b[i]&31]
	}
	p.code = string(b[:])
	p.expires = p.now().Add(codeLifetime)
}

// TryCode checks a code a client typed. A right one returns a new token (hex
// of 32 random bytes) and is used up. A wrong one counts, delays the next
// attempt (1 s, doubling to 30 s) and, at five, replaces the code. While the
// delay runs an attempt is refused without being looked at or counted. In
// both refusals retryAfter is how long to wait.
func (p *Pairing) TryCode(code string) (token string, ok bool, retryAfter time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if now.Before(p.notBefore) {
		return "", false, p.notBefore.Sub(now)
	}
	p.ensureLocked()
	code = strings.ToUpper(strings.TrimSpace(code))
	if p.code != "" && subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) == 1 {
		var b [tokenBytes]byte
		if _, err := io.ReadFull(p.rand, b[:]); err != nil {
			return "", false, 0
		}
		p.failures = 0
		p.notBefore = time.Time{}
		p.renewLocked()
		return hex.EncodeToString(b[:]), true, 0
	}
	p.failures++
	delay := maxBackoff
	if p.failures <= 6 {
		delay = min(minBackoff<<(p.failures-1), maxBackoff)
	}
	p.notBefore = now.Add(delay)
	p.wrong++
	if p.wrong >= maxWrongTries {
		p.renewLocked()
	}
	return "", false, delay
}

// HashToken returns the SHA-256 of token as lower-case hex: the only form of
// it that is stored.
func (p *Pairing) HashToken(token string) string { return HashToken(token) }

// HashToken is the package-level form of Pairing.HashToken.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CheckToken reports whether token is the one whose hash is hashHex.
func (p *Pairing) CheckToken(token, hashHex string) bool {
	if token == "" || hashHex == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(HashToken(token)), []byte(strings.ToLower(hashHex))) == 1
}
