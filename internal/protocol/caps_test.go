package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestComposeTokenAndCaps(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Tokens struct {
			Marker uint32 `json:"marker"`
			Cases  []struct {
				Random uint32 `json:"random"`
				Caps   byte   `json:"caps"`
				Token  uint32 `json:"token"`
			} `json:"cases"`
			NoMarker []uint32 `json:"noMarker"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Tokens.Cases) == 0 || len(g.Tokens.NoMarker) == 0 {
		t.Fatal("golden.json has no tokens section")
	}
	if g.Tokens.Marker != TokenMarker {
		t.Fatalf("TokenMarker %#x, golden %#x", TokenMarker, g.Tokens.Marker)
	}
	for _, c := range g.Tokens.Cases {
		if got := ComposeToken(c.Random, c.Caps); got != c.Token {
			t.Errorf("ComposeToken(%#x, %d) = %#x, want %#x", c.Random, c.Caps, got, c.Token)
		}
		if got := TokenCaps(c.Token); got != c.Caps {
			t.Errorf("TokenCaps(%#x) = %d, want %d", c.Token, got, c.Caps)
		}
	}
	for _, tok := range g.Tokens.NoMarker {
		if got := TokenCaps(tok); got != 0 {
			t.Errorf("TokenCaps(%#x) = %d, want 0", tok, got)
		}
	}
}

func TestComposeTokenProperties(t *testing.T) {
	if got := TokenCaps(0); got != 0 {
		t.Fatalf("TokenCaps(0) = %d", got)
	}
	if got := ComposeToken(0, 0); got == 0 {
		t.Fatal("ComposeToken(0, 0) is 0, the value that means no session")
	}
	// Caps above four bits and random bits below the top sixteen never leak in.
	if got := ComposeToken(0x1234FFFF, 0xF1); got != 0x12345A71 {
		t.Fatalf("got %#x", got)
	}
	if CapNoHold != 1 || CapRowPlaces != 2 || RequestNoHold != 1 {
		t.Fatal("flag values changed")
	}
}
