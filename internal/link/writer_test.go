package link

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/protocol"
)

// failFS is osFS with injectable failures and a log of renames.
type failFS struct {
	osFS
	failWrite  bool
	failRename bool
	renames    []string // base names renamed to
	creates    int      // Create calls
}

func (f *failFS) Create(p string) (bool, error) {
	f.creates++
	return f.osFS.Create(p)
}

var errInjected = errors.New("injected")

func (f *failFS) WriteFile(p string, data []byte) error {
	if f.failWrite {
		_ = f.osFS.WriteFile(p, data[:len(data)/2]) // leave a half-written temp behind
		return errInjected
	}
	return f.osFS.WriteFile(p, data)
}

func (f *failFS) Rename(o, n string) error {
	if f.failRename {
		return errInjected
	}
	f.renames = append(f.renames, filepath.Base(n))
	return f.osFS.Rename(o, n)
}

const testNonce = 0xabc

func newTest(t *testing.T) (*Writer, *failFS, string) {
	dir := t.TempDir()
	f := &failFS{}
	w := NewWriter(dir, testNonce)
	w.fs = f
	return w, f, dir
}

func names(t *testing.T, dir string) map[string]bool {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]bool{}
	for _, e := range es {
		m[e.Name()] = true
	}
	return m
}

// slotData reads the data bytes of a slot file; nil if the file is empty.
func slotData(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		return nil
	}
	return fontData(t, b)
}

func size(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// wantFrameBody is the body Send must have put in slot s for frame f.
func wantFrameBody(s uint32, f protocol.Frame) []byte {
	return protocol.SlotBody(protocol.SlotKindFrame, uint16(s), testNonce, f)
}

func TestSlotNamesGolden(t *testing.T) {
	raw, err := os.ReadFile("../protocol/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Slots struct {
			Constants struct {
				SessionFile string `json:"sessionFile"`
			} `json:"constants"`
			Names []struct {
				Slot uint32 `json:"slot"`
				Name string `json:"name"`
			} `json:"names"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Slots.Names) < 3 {
		t.Fatal("too few golden names")
	}
	for _, c := range g.Slots.Names {
		if got := SlotName(c.Slot); got != c.Name {
			t.Errorf("slot %d: %q, want %q", c.Slot, got, c.Name)
		}
	}
	if SessionFileName != g.Slots.Constants.SessionFile {
		t.Errorf("session file %q, want %q", SessionFileName, g.Slots.Constants.SessionFile)
	}
}

func TestNonceGolden(t *testing.T) {
	raw, err := os.ReadFile("../protocol/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Nonces []struct {
			Value uint32 `json:"value"`
			Hex   string `json:"hex"`
		} `json:"nonces"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Nonces) < 4 {
		t.Fatal("too few nonce cases")
	}
	for _, c := range g.Nonces {
		if got := NonceString(c.Value); got != c.Hex {
			t.Errorf("%d: %s != %s", c.Value, got, c.Hex)
		}
	}
}

func TestEnsurePoolCreatesEveryEmptySlotAndSentinel(t *testing.T) {
	if testing.Short() {
		t.Skip("creates the whole production pool")
	}
	dir := filepath.Join(t.TempDir(), "linkdata") // does not exist yet
	w := NewWriter(dir, 1)
	n, err := w.EnsurePool()
	if err != nil {
		t.Fatal(err)
	}
	if n != protocol.PoolSize+1 {
		t.Fatalf("created %d, want %d", n, protocol.PoolSize+1)
	}
	got := names(t, dir)
	if len(got) != protocol.PoolSize+1 {
		t.Fatalf("%d files on disk", len(got))
	}
	for _, s := range []uint32{1, 2, 9999, protocol.PoolSize} {
		if !got[SlotName(s)] || size(t, filepath.Join(dir, SlotName(s))) != 0 {
			t.Errorf("slot %d missing or not empty", s)
		}
	}
	if !got[SessionFileName] || got[SlotName(0)] || got[SlotName(protocol.PoolSize+1)] {
		t.Error("sentinel missing or pool bounds wrong")
	}
}

func TestEnsurePoolIsIdempotentAndNeverModifies(t *testing.T) {
	dir := t.TempDir()
	f := &failFS{}
	w := NewWriter(dir, testNonce, WithPool(128))
	w.fs = f
	if _, err := w.EnsurePool(); err != nil {
		t.Fatal(err)
	}
	// A complete pool is recognised from one listing: nothing is opened.
	f.creates = 0
	if n, err := w.EnsurePool(); err != nil || n != 0 || f.creates != 0 {
		t.Fatalf("complete pool: created %d, %d create calls, err %v", n, f.creates, err)
	}
	if err := w.Send(5, protocol.MsgState, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.StartSession(); err != nil {
		t.Fatal(err)
	}
	// Remove one slot: only that one may be recreated.
	if err := os.Remove(filepath.Join(dir, SlotName(77))); err != nil {
		t.Fatal(err)
	}
	slot5, _ := os.ReadFile(filepath.Join(dir, SlotName(5)))
	sentinel, _ := os.ReadFile(filepath.Join(dir, SessionFileName))
	n, err := w.EnsurePool()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || f.creates != 1 {
		t.Fatalf("created %d with %d create calls, want 1 and 1", n, f.creates)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, SlotName(5))); !bytes.Equal(after, slot5) || len(after) == 0 {
		t.Error("a written slot was modified")
	}
	if after, _ := os.ReadFile(filepath.Join(dir, SessionFileName)); !bytes.Equal(after, sentinel) || len(after) == 0 {
		t.Error("the sentinel was modified")
	}
	if n, err := w.EnsurePool(); err != nil || n != 0 {
		t.Fatalf("third run created %d, err %v", n, err)
	}
}

func TestSendWritesFrameAsFontInTheNamedSlot(t *testing.T) {
	w, fs, dir := newTest(t)
	payload := []byte{0xF0, 0x00, 0xFF}
	if err := w.Send(3, protocol.MsgState, payload); err != nil {
		t.Fatal(err)
	}
	frame := protocol.Encode(protocol.MsgState, 0, payload)[0]
	if got := slotData(t, dir, SlotName(3)); !bytes.Equal(got, wantFrameBody(3, frame)) {
		t.Fatalf("slot 3 body %x, want %x", got, wantFrameBody(3, frame))
	}
	if len(fs.renames) != 1 || fs.renames[0] != SlotName(3) {
		t.Fatalf("renames %v", fs.renames)
	}
	if err := w.Send(4, protocol.MsgState, payload); err != nil {
		t.Fatal(err)
	}
	// The sequence advances per message.
	frame2 := protocol.Encode(protocol.MsgState, 1, payload)[0]
	if got := slotData(t, dir, SlotName(4)); !bytes.Equal(got, wantFrameBody(4, frame2)) {
		t.Fatalf("second message did not carry seq 1: %x", got)
	}
}

func TestSendAcrossChunksUsesConsecutiveSlots(t *testing.T) {
	w, _, dir := newTest(t)
	payload := make([]byte, 300)
	for i := range payload {
		payload[i] = byte(i)
	}
	if err := w.Send(10, protocol.MsgState, payload); err != nil {
		t.Fatal(err)
	}
	frames := protocol.Encode(protocol.MsgState, 0, payload)
	if len(frames) != 2 {
		t.Fatalf("test assumes 2 frames, got %d", len(frames))
	}
	for k, f := range frames {
		s := uint32(10 + k)
		if got := slotData(t, dir, SlotName(s)); !bytes.Equal(got, wantFrameBody(s, f)) {
			t.Errorf("slot %d body wrong", s)
		}
	}
	if names(t, dir)[SlotName(12)] {
		t.Error("a third slot was written")
	}
	// The pair also round-trips through the real decoder.
	var got []protocol.Frame
	for k := range frames {
		body := slotData(t, dir, SlotName(uint32(10+k)))
		got = append(got, protocol.Frame(body[protocol.SlotPrefixBytes:]))
	}
	mt, _, p, err := protocol.Decode(got)
	if err != nil || mt != protocol.MsgState || !bytes.Equal(p, payload) {
		t.Fatalf("decode: %v %d", err, mt)
	}
}

func TestSendRefusesSlotsOutsideThePoolAndWritesNothing(t *testing.T) {
	w, _, dir := newTest(t)
	for _, c := range []struct {
		slot uint32
		n    int
	}{{0, 1}, {protocol.PoolSize + 1, 1}, {protocol.PoolSize, 300}, {protocol.PoolSize - 0, 600}, {0xFFFFFFFF, 2}} {
		if err := w.Send(c.slot, protocol.MsgState, make([]byte, c.n)); err == nil {
			t.Errorf("slot %d with %d bytes: expected refusal", c.slot, c.n)
		}
	}
	if err := w.SendNoChange(0); err == nil {
		t.Error("no-change into slot 0 accepted")
	}
	if err := w.SendNoChange(protocol.PoolSize + 1); err == nil {
		t.Error("no-change past the pool accepted")
	}
	if len(names(t, dir)) != 0 {
		t.Fatalf("refused sends wrote %v", names(t, dir))
	}
	if w.seq != 0 {
		t.Error("a refused send advanced the sequence")
	}
	// The last slot itself is fine.
	if err := w.Send(protocol.PoolSize, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
}

func TestOversizedPayloadErrors(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.Send(1, protocol.MsgState, make([]byte, 255*255+1)); err == nil {
		t.Fatal("expected error")
	}
	if len(names(t, dir)) != 0 {
		t.Fatal("wrote files")
	}
}

func TestSendNoChangeWritesPrefixOnly(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.SendNoChange(5); err != nil {
		t.Fatal(err)
	}
	want := protocol.SlotBody(protocol.SlotKindNoChange, 5, testNonce, nil)
	if got := slotData(t, dir, SlotName(5)); !bytes.Equal(got, want) || len(got) != protocol.SlotPrefixBytes {
		t.Fatalf("got %x want %x", got, want)
	}
	if w.seq != 0 {
		t.Error("SendNoChange must not advance the message sequence")
	}
}

func TestRewritingASlotIsAllowed(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.SendNoChange(5); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(5, protocol.MsgState, []byte{9}); err != nil {
		t.Fatalf("rewrite refused: %v", err)
	}
	frame := protocol.Encode(protocol.MsgState, 0, []byte{9})[0]
	if got := slotData(t, dir, SlotName(5)); !bytes.Equal(got, wantFrameBody(5, frame)) {
		t.Fatal("slot 5 does not hold the newer answer")
	}
}

func TestWritesAreAtomicAndLeaveNoTemp(t *testing.T) {
	w, fs, dir := newTest(t)
	if err := w.Send(1, protocol.MsgState, make([]byte, 300)); err != nil {
		t.Fatal(err)
	}
	if err := w.SendNoChange(3); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteSession(7); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	if len(got) != 4 || !got[SlotName(1)] || !got[SlotName(2)] || !got[SlotName(3)] || !got[SessionFileName] {
		t.Fatalf("directory holds %v", got)
	}
	// Every file reached its final name by rename, never by a direct write.
	if len(fs.renames) != 4 {
		t.Fatalf("renames %v", fs.renames)
	}
	for n := range got {
		if tmpFileName.MatchString(n) {
			t.Errorf("temp file %s left behind", n)
		}
	}
}

func TestTempNameNeverMatchesSlotOrSentinel(t *testing.T) {
	w := NewWriter(t.TempDir(), 0xdeadbeef)
	n := w.tmpName()
	if slotFileName.MatchString(n) || n == SessionFileName || oldFileName.MatchString(n) || !tmpFileName.MatchString(n) {
		t.Fatalf("temp name %q has the wrong grammar", n)
	}
}

func TestFailedWriteKeepsTheTargetAndRemovesTheTemp(t *testing.T) {
	for _, mode := range []string{"write", "rename"} {
		t.Run(mode, func(t *testing.T) {
			w, fs, dir := newTest(t)
			if err := w.SendNoChange(1); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(dir, SlotName(1)))
			fs.failWrite, fs.failRename = mode == "write", mode == "rename"
			if err := w.Send(1, protocol.MsgState, []byte{1}); !errors.Is(err, errInjected) {
				t.Fatalf("err = %v", err)
			}
			if after, _ := os.ReadFile(filepath.Join(dir, SlotName(1))); !bytes.Equal(before, after) {
				t.Error("the target changed although the write failed")
			}
			got := names(t, dir)
			if len(got) != 1 || !got[SlotName(1)] {
				t.Errorf("temp file left behind: %v", got)
			}
			if w.seq != 0 {
				t.Error("a failed send advanced the sequence")
			}
		})
	}
}

func TestSweepTruncatesButKeepsFiles(t *testing.T) {
	w, _, dir := newTest(t)
	for i := range 4 {
		if err := w.Send(uint32(i+1), protocol.MsgState, []byte{0xFF}); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(dir, "zzz.ttf")
	if err := os.WriteFile(other, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.Sweep(1); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	for s := uint32(1); s <= 4; s++ {
		if !got[SlotName(s)] {
			t.Fatalf("slot %d was deleted: Sweep must truncate, not remove", s)
		}
		empty := size(t, filepath.Join(dir, SlotName(s))) == 0
		if (s < 4) != empty {
			t.Errorf("slot %d empty=%v", s, empty)
		}
	}
	if size(t, other) != 4 {
		t.Error("Sweep touched a file it never wrote")
	}
	if err := w.Sweep(0); err != nil {
		t.Fatal(err)
	}
	if size(t, filepath.Join(dir, SlotName(4))) == 0 {
		t.Error("Sweep(0) must never empty the newest message")
	}
}

func TestSweepKeepsWholeMessages(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.Send(1, protocol.MsgState, make([]byte, 300)); err != nil { // slots 1,2
		t.Fatal(err)
	}
	if err := w.Sweep(1); err != nil {
		t.Fatal(err)
	}
	if size(t, filepath.Join(dir, SlotName(1))) == 0 || size(t, filepath.Join(dir, SlotName(2))) == 0 {
		t.Fatal("Sweep(1) split a two-frame message")
	}
	if err := w.Send(3, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Sweep(1); err != nil {
		t.Fatal(err)
	}
	if size(t, filepath.Join(dir, SlotName(1))) != 0 || size(t, filepath.Join(dir, SlotName(2))) != 0 || size(t, filepath.Join(dir, SlotName(3))) == 0 {
		t.Fatal("old message should be emptied whole, newest kept")
	}
}

func TestCleanTruncatesSlotsAndRemovesOnlyOwnGrammar(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.Send(1, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(2, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.StartSession(); err != nil {
		t.Fatal(err)
	}
	remove := []string{
		"wowify-0000abcd-3.tmp",      // our temp grammar
		"00000abd_1_b0.ttf",          // old grammar
		"deadbeef_9_rdy3.ttf",        // old grammar
		"0000000f_12_nil31.ttf",      // old grammar
		"00000abc_1000000_rdy31.ttf", // old grammar, even under the current nonce
	}
	keep := []string{
		"notes.ttf", "s123.ttf", "s000012.ttf", "s0000a.ttf", // near misses
		"s00001.ttf.bak", "xs00001.ttf", "ARIALN.TTF", "readme.txt", "00000abd_1_x0.ttf",
		"00000abc1_1_b0.ttf", "wowify-0000abcd-3.tmp.old", "wowify-xyz-3.tmp",
	}
	for _, n := range append(append([]string{}, remove...), keep...) {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "s99999.ttf"), 0o755); err != nil { // a directory with a slot name
		t.Fatal(err)
	}
	sentinel, _ := os.ReadFile(filepath.Join(dir, SessionFileName))
	if err := w.Clean(); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	for _, n := range remove {
		if got[n] {
			t.Errorf("%s survived", n)
		}
	}
	for _, n := range keep {
		if !got[n] {
			t.Errorf("%s was removed", n)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, n)); string(b) != "x" {
			t.Errorf("%s was modified", n)
		}
	}
	if !got["s99999.ttf"] {
		t.Error("a directory was removed")
	}
	for _, s := range []uint32{1, 2} {
		if !got[SlotName(s)] || size(t, filepath.Join(dir, SlotName(s))) != 0 {
			t.Errorf("slot %d should exist and be empty", s)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, SessionFileName)); !bytes.Equal(after, sentinel) {
		t.Error("Clean touched the sentinel")
	}
	if len(got) != 2+1+len(keep)+1 { // two slots + sentinel + keepers + the s99999 directory
		t.Errorf("%d files left", len(got))
	}
}

func TestCleanOnMissingDirIsNotAnError(t *testing.T) {
	w := NewWriter(filepath.Join(t.TempDir(), "nope"), 1)
	if err := w.Clean(); err != nil {
		t.Fatal(err)
	}
}

func sentinelToken(t *testing.T, dir string) uint32 {
	t.Helper()
	b := slotData(t, dir, SessionFileName)
	if len(b) != protocol.SlotPrefixBytes || b[0] != protocol.SlotKindSession {
		t.Fatalf("sentinel body %x", b)
	}
	if protocol.CRC8(b[:7]) != b[7] || b[1] != 0 || b[2] != 0 {
		t.Fatalf("sentinel prefix invalid: %x", b)
	}
	return uint32(b[3])<<24 | uint32(b[4])<<16 | uint32(b[5])<<8 | uint32(b[6])
}

func TestWriteSessionMatchesGolden(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.WriteSession(0xa1b2c3d4); err != nil {
		t.Fatal(err)
	}
	want, _ := hex.DecodeString("030000a1b2c3d443") // golden "session token"
	if got := slotData(t, dir, SessionFileName); !bytes.Equal(got, want) {
		t.Fatalf("got %x want %x", got, want)
	}
}

func TestStartSessionWritesARandomNonzeroToken(t *testing.T) {
	w, _, dir := newTest(t)
	seq := []uint32{0x11223344}
	w.rand = func() (uint32, error) { v := seq[0]; seq = seq[1:]; return v, nil }
	tok, err := w.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	if tok != protocol.ComposeToken(0x11223344, tokenCaps) || sentinelToken(t, dir) != tok {
		t.Fatalf("token %#x, sentinel %#x", tok, sentinelToken(t, dir))
	}
	// And with the real generator: nonzero and different run to run.
	seen := map[uint32]bool{}
	for range 20 {
		w2 := NewWriter(t.TempDir(), 1)
		v, err := w2.StartSession()
		if err != nil || v == 0 {
			t.Fatalf("token %d err %v", v, err)
		}
		seen[v] = true
	}
	if len(seen) < 2 {
		t.Error("tokens do not look random")
	}
}

func TestOnHelloRotatesOnlyWhenTheCurrentTokenWasRead(t *testing.T) {
	w, _, dir := newTest(t)
	next := uint32(100)
	w.rand = func() (uint32, error) { next += 0x10000; return next, nil }
	if err := w.OnHello(0); err != nil { // before any session
		t.Fatal(err)
	}
	if names(t, dir)[SessionFileName] {
		t.Fatal("OnHello wrote a sentinel before StartSession")
	}
	tok, err := w.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []uint32{0, tok + 1, 1} {
		if err := w.OnHello(other); err != nil {
			t.Fatal(err)
		}
		if sentinelToken(t, dir) != tok {
			t.Fatalf("hello token %d rotated the sentinel", other)
		}
	}
	if err := w.OnHello(tok); err != nil {
		t.Fatal(err)
	}
	tok2 := sentinelToken(t, dir)
	if tok2 == tok || tok2 == 0 {
		t.Fatalf("token did not rotate: %d -> %d", tok, tok2)
	}
	// The old token no longer rotates anything; the new one does.
	if err := w.OnHello(tok); err != nil || sentinelToken(t, dir) != tok2 {
		t.Fatal("a stale token rotated the sentinel")
	}
	if err := w.OnHello(tok2); err != nil || sentinelToken(t, dir) == tok2 {
		t.Fatal("the new token did not rotate")
	}
}

func TestRotationNeverRepeatsTheCurrentToken(t *testing.T) {
	w, _, dir := newTest(t)
	// Draws that differ only in the low 16 bits compose to the same token.
	seq := []uint32{0x00050000, 0x00050000, 0x0005FFFF, 0x00060000}
	w.rand = func() (uint32, error) { v := seq[0]; seq = seq[1:]; return v, nil }
	first, err := w.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.OnHello(first); err != nil {
		t.Fatal(err)
	}
	if got, want := sentinelToken(t, dir), protocol.ComposeToken(0x00060000, tokenCaps); got != want {
		t.Fatalf("rotated to %#x, want %#x", got, want)
	}
}

// tokenCaps is what every session token this writer draws announces.
const tokenCaps = protocol.CapNoHold | protocol.CapRowPlaces

func TestStartSessionTokenCarriesCaps(t *testing.T) {
	w, _, dir := newTest(t)
	seq := []uint32{0xFFFFFFFF, 0x00000000, 0x12340000}
	w.rand = func() (uint32, error) { v := seq[0]; seq = seq[1:]; return v, nil }
	prev := uint32(0)
	for range 3 {
		w.token = 0
		tok, err := w.StartSession()
		if err != nil {
			t.Fatal(err)
		}
		if tok == 0 || tok == prev || protocol.TokenCaps(tok) != tokenCaps || sentinelToken(t, dir) != tok {
			t.Fatalf("token %#x after %#x: caps %d, sentinel %#x", tok, prev, protocol.TokenCaps(tok), sentinelToken(t, dir))
		}
		prev = tok
	}
}

func TestOnHelloRotatedTokenCarriesCaps(t *testing.T) {
	w, _, dir := newTest(t)
	seq := []uint32{0xFFFFFFFF, 0xFFFF0000, 0x00000000, 0x12340000}
	w.rand = func() (uint32, error) { v := seq[0]; seq = seq[1:]; return v, nil }
	tok, err := w.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := w.OnHello(tok); err != nil {
			t.Fatal(err)
		}
		next := sentinelToken(t, dir)
		if next == 0 || next == tok || protocol.TokenCaps(next) != tokenCaps {
			t.Fatalf("rotated %#x to %#x", tok, next)
		}
		tok = next
	}
}

func TestNewTokenGivesUpOnAStuckSource(t *testing.T) {
	w, _, _ := newTest(t)
	w.rand = func() (uint32, error) { return 0x00070000, nil }
	if _, err := w.StartSession(); err != nil {
		t.Fatal(err)
	}
	if err := w.OnHello(w.Token()); err == nil {
		t.Fatal("a source that only repeats the current token did not end in an error")
	}
}

func TestSweepNeverEmptiesASlotAKeptMessageRewrote(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.Send(7, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(8, protocol.MsgState, []byte{2}); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(7, protocol.MsgState, []byte{3}); err != nil { // rewrite of slot 7
		t.Fatal(err)
	}
	if err := w.Sweep(1); err != nil {
		t.Fatal(err)
	}
	if size(t, filepath.Join(dir, SlotName(7))) == 0 {
		t.Error("the rewritten slot 7 was emptied by the sweep of its older message")
	}
	if size(t, filepath.Join(dir, SlotName(8))) != 0 {
		t.Error("slot 8 should have been swept")
	}
}

func TestSetNonceChangesBodiesAndResetsSeq(t *testing.T) {
	w, _, dir := newTest(t)
	if err := w.Send(1, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
	w.SetNonce(0x77)
	if err := w.Send(2, protocol.MsgState, []byte{1}); err != nil {
		t.Fatal(err)
	}
	frame := protocol.Encode(protocol.MsgState, 0, []byte{1})[0]
	want := protocol.SlotBody(protocol.SlotKindFrame, 2, 0x77, frame)
	if got := slotData(t, dir, SlotName(2)); !bytes.Equal(got, want) {
		t.Fatalf("got %x want %x", got, want)
	}
}

func TestSmallPoolCreatesExactlyNSlots(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "linkdata")
	for _, bad := range []int{0, -1, protocol.PoolSize + 1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("WithPool(%d) accepted", bad)
				}
			}()
			WithPool(bad)
		}()
	}
	w := NewWriter(dir, 1, WithPool(8))
	n, err := w.EnsurePool()
	if err != nil || n != 9 {
		t.Fatalf("created %d, err %v; want 8 slots + session", n, err)
	}
	got := names(t, dir)
	if len(got) != 9 || !got[SessionFileName] || !got[SlotName(8)] || got[SlotName(9)] {
		t.Fatalf("files: %v", got)
	}
	if err := w.Send(8, protocol.MsgState, []byte{1}); err != nil {
		t.Fatalf("slot 8 refused: %v", err)
	}
	if err := w.SendNoChange(9); err == nil {
		t.Fatal("slot 9 accepted in a pool of 8")
	}
	if err := w.Send(9, protocol.MsgState, []byte{1}); err == nil {
		t.Fatal("Send at slot 9 accepted in a pool of 8")
	}
	if size(t, filepath.Join(dir, SlotName(8))) == 0 {
		t.Fatal("slot 8 not written")
	}
}

// Only a missing file counts as no session: any other lookup error (access
// denied, a sharing violation during a scan) is not proof the folder was replaced.
func TestHasSessionIsFalseOnlyForAMissingFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs a name the file system rejects without saying the file is missing")
	}
	dir := filepath.Join(t.TempDir(), "a*b")
	if _, err := os.Lstat(filepath.Join(dir, SessionFileName)); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Skipf("lookup error %v is not the kind this test needs", err)
	}
	if !NewWriter(dir, 0).HasSession() {
		t.Fatal("an unreadable lookup counted as a missing session file")
	}
	if NewWriter(t.TempDir(), 0).HasSession() {
		t.Fatal("a missing session file counted as present")
	}
}

func TestStartSessionAvoidsTheTokenOnDisk(t *testing.T) {
	w, _, dir := newTest(t)
	old := protocol.ComposeToken(0x12340000, tokenCaps)
	if err := os.WriteFile(filepath.Join(dir, SessionFileName), sessionFile(old), 0o644); err != nil {
		t.Fatal(err)
	}
	seq := []uint32{0x1234ABCD, 0x56780000}
	w.rand = func() (uint32, error) { v := seq[0]; seq = seq[1:]; return v, nil }
	tok, err := w.StartSession()
	if err != nil {
		t.Fatal(err)
	}
	if tok == old || tok != protocol.ComposeToken(0x56780000, tokenCaps) || sentinelToken(t, dir) != tok {
		t.Fatalf("token %#x, sentinel %#x, on disk before %#x", tok, sentinelToken(t, dir), old)
	}
}

func TestStartSessionWithoutAUsableSessionFile(t *testing.T) {
	for name, content := range map[string][]byte{
		"missing": nil,
		"empty":   {},
		"garbage": []byte("not a font at all"),
		"short":   sessionFile(0x12345A71)[:5],
	} {
		t.Run(name, func(t *testing.T) {
			w, _, dir := newTest(t)
			if content != nil {
				if err := os.WriteFile(filepath.Join(dir, SessionFileName), content, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			w.rand = func() (uint32, error) { return 0x12340000, nil }
			tok, err := w.StartSession()
			if err != nil || tok != protocol.ComposeToken(0x12340000, tokenCaps) || sentinelToken(t, dir) != tok {
				t.Fatalf("token %#x, err %v", tok, err)
			}
		})
	}
}
