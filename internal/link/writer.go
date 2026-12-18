// Package link writes the addon's inbound channel: a pool of pre-existing
// "slot" files that the companion replaces with real TrueType fonts whose glyph
// advance widths are the message bytes (see addon/WoWify/Link/Reader.lua).
//
// The game only learns the set of paths when the UI loads, so every slot must
// exist (empty) before then (EnsurePool). Every write is a temp file renamed
// into place, so the game can never load half a font.
package link

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// SessionFileName is the sentinel the addon reads to tell a client restart from
// a /reload. It holds a SlotKindSession body.
const SessionFileName = "session.ttf"

// SlotName is the file name of slot n: s00001.ttf .. s16384.ttf.
func SlotName(n uint32) string { return fmt.Sprintf("s%05d.ttf", n) }

type fileSystem interface {
	// Create makes an empty file at p unless one exists; created reports whether
	// it did. An existing file is never modified.
	Create(p string) (created bool, err error)
	// Names lists the entries of dir.
	Names(dir string) ([]string, error)
	WriteFile(p string, data []byte) error
	Rename(oldp, newp string) error
	Truncate(p string) error
	Remove(p string) error
}

type osFS struct{}

func (osFS) Create(p string) (bool, error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, f.Close()
}
func (osFS) Names(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}
func (osFS) WriteFile(p string, data []byte) error { return os.WriteFile(p, data, 0o644) }
func (osFS) Rename(o, n string) error              { return os.Rename(o, n) }
func (osFS) Truncate(p string) error               { return os.Truncate(p, 0) }
func (osFS) Remove(p string) error                 { return os.Remove(p) }

// span is one message: the inclusive slot range it occupies.
type span struct{ first, last uint32 }

// Writer answers the addon by writing slot fonts under dir.
type Writer struct {
	mu     sync.Mutex
	dir    string
	nonce  uint32
	seq    uint8
	msgs   []span // sent messages, oldest first, not yet swept
	fs     fileSystem
	tmpSeq uint64
	token  uint32 // current session token; 0 until StartSession
	rand   func() (uint32, error)
	pool   uint32 // slot count; 0 means protocol.PoolSize

	// lastFrames and lastBytes count the slot files and font bytes written by
	// the latest SendNoChange or Send, for the timing aid. Guarded by mu.
	lastFrames, lastBytes int
}

// Option configures a Writer.
type Option func(*Writer)

// WithPool makes the pool n slots instead of protocol.PoolSize, which is what
// the addon expects: it is for tests and tools that need a small directory. It
// sets what EnsurePool creates and the slot range every send is checked
// against. It panics when n is outside 1..protocol.PoolSize.
func WithPool(n int) Option {
	if n < 1 || n > protocol.PoolSize {
		panic(fmt.Sprintf("link: pool size %d outside 1..%d", n, protocol.PoolSize))
	}
	return func(w *Writer) { w.pool = uint32(n) }
}

// NewWriter returns a writer for dir (the addon's linkdata directory). The
// nonce is the addon load the answers are for; it is baked into every slot body.
func NewWriter(dir string, nonce uint32, opts ...Option) *Writer {
	w := &Writer{dir: dir, nonce: nonce, fs: osFS{}, rand: randomUint32}
	for _, o := range opts {
		o(w)
	}
	return w
}

// SetNonce points the writer at a new addon load (a /reload draws a new nonce)
// and restarts the message sequence, as a fresh writer would. The sweep ledger
// and the session token are kept: the sentinel outlives addon loads.
func (w *Writer) SetNonce(nonce uint32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nonce, w.seq = nonce, 0
}

// NonceString renders a nonce as exactly 8 lowercase hex digits, matching the
// addon's Reader.FormatNonce (vectors in protocol/testdata/golden.json).
func NonceString(n uint32) string { return fmt.Sprintf("%08x", n) }

func randomUint32() (uint32, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b[:]), nil
}

// tmpName is a temp file name of this package's grammar (tmpFileName). It never
// matches a slot or the sentinel, and the game never indexes a .tmp.
func (w *Writer) tmpName() string {
	w.tmpSeq++
	// The process id keeps two writers on one directory (the harness and a
	// companion, say) from renaming each other's half-written file.
	return fmt.Sprintf("wowify-%s-%d-%d.tmp", NonceString(w.nonce), os.Getpid(), w.tmpSeq)
}

// writeAtomic writes font data to name via a temp file in the same directory
// renamed over the target. The temp file is removed on failure.
func (w *Writer) writeAtomic(name string, body []byte) error {
	font := BuildFont(body)
	if font == nil {
		return errors.New("link: slot body too large")
	}
	tmp := filepath.Join(w.dir, w.tmpName())
	w.lastFrames++
	w.lastBytes += len(font)
	if err := w.fs.WriteFile(tmp, font); err != nil {
		_ = w.fs.Remove(tmp)
		return err
	}
	if err := w.fs.Rename(tmp, filepath.Join(w.dir, name)); err != nil {
		_ = w.fs.Remove(tmp)
		return err
	}
	return nil
}

func (w *Writer) poolSize() uint32 {
	if w.pool == 0 {
		return protocol.PoolSize
	}
	return w.pool
}

func (w *Writer) checkSlots(first uint32, n int) error {
	if first == 0 || uint64(first)+uint64(n)-1 > uint64(w.poolSize()) {
		return fmt.Errorf("link: slots %d..%d outside the pool 1..%d", first, uint64(first)+uint64(n)-1, w.poolSize())
	}
	return nil
}

// HasSession reports whether the sentinel file exists. Before EnsurePool that
// tells a link directory that was set up earlier from a new one.
func (w *Writer) HasSession() bool {
	_, err := os.Lstat(filepath.Join(w.dir, SessionFileName))
	// Only a file that is not there counts as missing: another lookup error
	// (access denied, a sharing violation) says nothing about the folder.
	return !errors.Is(err, fs.ErrNotExist)
}

// Token is the session token the sentinel holds now, 0 before StartSession.
func (w *Writer) Token() uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.token
}

// EnsurePool creates every missing slot file and the sentinel as an empty file.
// Existing files are never modified. created counts the files made: if it is
// non-zero the game must /reload (or restart) before those slots exist for it.
func (w *Writer) EnsurePool() (created int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Only the last directory is ever created. The parent must already be
	// there: it is the addon's own folder, and a mistyped path must fail
	// rather than grow a tree of 16,385 files somewhere else.
	if _, err := os.Stat(filepath.Dir(w.dir)); err != nil {
		return 0, fmt.Errorf("link: the addon folder is missing: %w", err)
	}
	if err := os.Mkdir(w.dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return 0, err
	}
	// One listing instead of one open per file: on every start but the first
	// the whole pool is already there.
	listed, err := w.fs.Names(w.dir)
	if err != nil {
		return 0, err
	}
	have := make(map[string]struct{}, len(listed))
	for _, n := range listed {
		have[strings.ToLower(n)] = struct{}{} // the file system does not tell case apart
	}
	names := make([]string, 0, w.poolSize()+1)
	for n := uint32(1); n <= w.poolSize(); n++ {
		names = append(names, SlotName(n))
	}
	names = append(names, SessionFileName)
	for _, n := range names {
		if _, ok := have[n]; ok {
			continue
		}
		made, err := w.fs.Create(filepath.Join(w.dir, n))
		if err != nil {
			return created, err
		}
		if made {
			created++
		}
	}
	return created, nil
}

// LastWrite is how many slot files, and how many bytes of them, the latest
// SendNoChange or Send wrote (attempted, when it failed). It is a measuring aid.
func (w *Writer) LastWrite() (frames, bytes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastFrames, w.lastBytes
}

// SendNoChange answers slot with "nothing changed: your own extrapolation still
// stands". It does not advance the message sequence.
func (w *Writer) SendNoChange(slot uint32) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lastFrames, w.lastBytes = 0, 0
	if err := w.checkSlots(slot, 1); err != nil {
		return err
	}
	if err := w.writeAtomic(SlotName(slot), protocol.SlotBody(protocol.SlotKindNoChange, uint16(slot), w.nonce, nil)); err != nil {
		return err
	}
	w.msgs = append(w.msgs, span{slot, slot})
	return nil
}

// Send encodes payload and writes it starting at slot, which the addon chose in
// its request. A payload needing several frames uses slot, slot+1, ... one slot
// per frame. Nothing is written if any target is outside the pool. Rewriting a
// slot is allowed: it replaces an answer the game has not loaded yet.
func (w *Writer) Send(slot uint32, msgType byte, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lastFrames, w.lastBytes = 0, 0
	frames := protocol.Encode(msgType, w.seq, payload)
	if frames == nil {
		return errors.New("link: payload too large")
	}
	if err := w.checkSlots(slot, len(frames)); err != nil {
		return err
	}
	// Record the span first so a partial write is still swept.
	w.msgs = append(w.msgs, span{slot, slot + uint32(len(frames)) - 1})
	for k, f := range frames {
		s := slot + uint32(k)
		if err := w.writeAtomic(SlotName(s), protocol.SlotBody(protocol.SlotKindFrame, uint16(s), w.nonce, f)); err != nil {
			// Chunks of this message are already on disk: the next message
			// must not share their sequence number. With nothing written the
			// number is kept, so a plain retry is the same message.
			if k > 0 {
				w.seq++
			}
			return err
		}
	}
	w.seq++
	return nil
}

// WriteSession writes the sentinel: a kind-3 body whose nonce field is token.
func (w *Writer) WriteSession(token uint32) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writeSession(token)
}

func (w *Writer) writeSession(token uint32) error {
	return w.writeAtomic(SessionFileName, protocol.SlotBody(protocol.SlotKindSession, 0, token, nil))
}

// maxTokenDraws bounds the redraws of newToken. Only the top 16 bits of a draw
// reach the token, so a draw repeats the current token one time in 65536; a
// source that never leaves it is broken, and ending in an error beats a hang.
const maxTokenDraws = 64

// newToken draws a random token that carries the capability marker (so it is
// never zero) and differs from the current one and from onDisk, the bytes of
// the session file as they were before this run wrote it (nil for none).
func (w *Writer) newToken(onDisk []byte) (uint32, error) {
	for range maxTokenDraws {
		r, err := w.rand()
		if err != nil {
			return 0, err
		}
		t := protocol.ComposeToken(r, protocol.CapNoHold|protocol.CapRowPlaces)
		if t != w.token && !bytes.Equal(onDisk, sessionFile(t)) {
			return t, nil
		}
	}
	return 0, fmt.Errorf("link: no new session token after %d draws", maxTokenDraws)
}

// sessionFile is the exact content of the session file for token.
func sessionFile(token uint32) []byte {
	return BuildFont(protocol.SlotBody(protocol.SlotKindSession, 0, token, nil))
}

// StartSession writes a fresh random token that carries the capability marker
// to the sentinel and remembers it. The token also differs from the one the
// file held before, which a game that is still running may have read: a
// missing or unreadable file counts as none.
func (w *Writer) StartSession() (uint32, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	onDisk, _ := os.ReadFile(filepath.Join(w.dir, SessionFileName))
	t, err := w.newToken(onDisk)
	if err != nil {
		return 0, err
	}
	if err := w.writeSession(t); err != nil {
		return 0, err
	}
	w.token = t
	return t, nil
}

// OnHello handles the session token a hello reported. If it equals the current
// token the addon has consumed it (the game caches the file at first read), so
// a new one is written for the next client session. Anything else, including
// 0 (the addon read none), changes nothing.
func (w *Writer) OnHello(reported uint32) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.token == 0 || reported != w.token {
		return nil
	}
	t, err := w.newToken(nil)
	if err != nil {
		return err
	}
	if err := w.writeSession(t); err != nil {
		return err
	}
	w.token = t
	return nil
}

// Sweep keeps the newest keepMessages MESSAGES (minimum 1) and truncates to
// zero bytes the slots of every older message sent by this writer. The files
// stay: a slot that vanished would be unknown to the game for the rest of the
// session. A loaded slot is served from the game's cache, so emptying it on
// disk is safe. A multi-frame message is kept or swept whole, and a slot that a
// kept message rewrote is left alone.
func (w *Writer) Sweep(keepMessages int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	keep := max(keepMessages, 1)
	if len(w.msgs) <= keep {
		return nil
	}
	// A slot rewritten by a kept message holds the newer answer: never empty it.
	kept := map[uint32]bool{}
	for _, m := range w.msgs[len(w.msgs)-keep:] {
		for s := m.first; s <= m.last; s++ {
			kept[s] = true
		}
	}
	var firstErr error
	var retry []span
	for _, m := range w.msgs[:len(w.msgs)-keep] {
		for s := m.first; s <= m.last; s++ {
			if kept[s] {
				continue
			}
			if err := w.fs.Truncate(filepath.Join(w.dir, SlotName(s))); err != nil && !errors.Is(err, os.ErrNotExist) {
				if firstErr == nil {
					firstErr = err
				}
				retry = append(retry, span{s, m.last})
				break
			}
		}
	}
	w.msgs = append(retry, w.msgs[len(w.msgs)-keep:]...)
	return firstErr
}

var (
	// slotFileName matches exactly the slot names SlotName produces.
	slotFileName = regexp.MustCompile(`^s[0-9]{5}\.ttf$`)
	// tmpFileName matches exactly the temp names tmpName produces.
	tmpFileName = regexp.MustCompile(`^wowify-[0-9a-f]{8}-[0-9]+(-[0-9]+)?\.tmp$`)
	// oldFileName matches the retired bit-file grammar:
	// <8 hex>_<generation>_(b|rdy|nil)<index>.ttf.
	oldFileName = regexp.MustCompile(`^[0-9a-f]{8}_[0-9]+_(?:b|rdy|nil)[0-9]+\.ttf$`)
)

// Clean reclaims disk at start: it truncates every non-empty slot file, deletes
// leftover temp files and leftover files of the retired bit-file grammar. The
// prefix's nonce already makes a stale slot harmless; this is housekeeping.
//
// Acting is gated on the exact grammars above, not on ".ttf": dir is ultimately
// derived from a user-configured WoW install path, and "every .ttf" would make
// a mistyped path destructive to whatever lived there. Matching the writer's
// own grammar keeps this safe by construction rather than by the caller passing
// the right directory. Only base names from ReadDir inside w.dir are ever
// joined to w.dir, and any other name (the sentinel included) is left alone.
func (w *Writer) Clean() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	es, err := os.ReadDir(w.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var firstErr error
	note := func(err error) {
		if err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	for _, e := range es {
		n := e.Name()
		if e.IsDir() {
			continue
		}
		p := filepath.Join(w.dir, n)
		switch {
		case slotFileName.MatchString(n):
			if fi, err := e.Info(); err == nil && fi.Size() > 0 {
				note(w.fs.Truncate(p))
			}
		case tmpFileName.MatchString(n), oldFileName.MatchString(n):
			note(w.fs.Remove(p))
		}
	}
	return firstErr
}
