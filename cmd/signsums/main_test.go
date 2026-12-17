package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

func TestSignThenVerify(t *testing.T) {
	key, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "checksums.txt")
	if err := os.WriteFile(file, []byte("abc  wowify-companion.exe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"sign", file}, key, &out); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify", file}, key, &out); err != nil {
		t.Fatalf("verify its own signature: %v", err)
	}

	// The public key it prints is the one the companion verifies with.
	out.Reset()
	if err := run([]string{"pubkey"}, key, &out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file)
	sig, _ := os.ReadFile(file + ".sig")
	if err := update.Verify(strings.TrimSpace(out.String()), data, string(sig)); err != nil {
		t.Fatalf("the printed public key does not verify: %v", err)
	}

	// A changed file no longer matches.
	if err := os.WriteFile(file, []byte("abd  wowify-companion.exe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify", file}, key, &out); !errors.Is(err, update.ErrBadSignature) {
		t.Fatalf("a changed file: err = %v", err)
	}
}

func TestKeygenPrintsAUsableKey(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"keygen"}, "", &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out.String(), "\n")
	if len(lines) < 5 {
		t.Fatalf("output: %q", out.String())
	}
	priv, err := update.ParsePrivateKey(lines[1])
	if err != nil {
		t.Fatalf("the printed private key: %v", err)
	}
	if update.PublicKeyText(priv) != lines[4] {
		t.Fatalf("the printed public key is not the private key's: %q", out.String())
	}
}

func TestRefusesWithoutAKeyOrWithBadArguments(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{{"pubkey"}, {"sign", "x"}, {"verify", "x"}} {
		if err := run(args, "", &out); err == nil {
			t.Errorf("%v ran without a key", args)
		}
	}
	key, _ := update.GenerateKey()
	for _, args := range [][]string{nil, {"sign"}, {"nope"}, {"pubkey", "extra"}} {
		if err := run(args, key, &out); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if err := run([]string{"pubkey"}, "not a key", &out); err == nil {
		t.Error("a bad key was accepted")
	}
}
