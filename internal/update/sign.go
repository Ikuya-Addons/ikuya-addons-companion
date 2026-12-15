package update

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// SigningKey is the public half of the key releases are signed with, as
// standard base64 of its 32 bytes. It is set at build time, like Repo. A
// release's checksums.txt is trusted only when checksums.txt.sig is a
// signature of it by this key, so a release published by someone who does not
// hold the private half is refused, whatever its checksums say.
var SigningKey = ""

const (
	signatureAsset   = "checksums.txt.sig"
	maxSignatureText = 1 << 10
)

var (
	// ErrNoSigningKey means this build cannot tell a genuine release from
	// another: it was built without the key releases are signed with.
	ErrNoSigningKey = errors.New("this build cannot verify updates")
	// ErrBadSignature means checksums.txt is not what the release's signer
	// signed.
	ErrBadSignature = errors.New("the release's checksums do not match their signature")
)

// GenerateKey makes a new signing key and returns its private half as text
// (standard base64 of the 32-byte seed), the form ParsePrivateKey reads.
func GenerateKey() (private string, err error) {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return "", fmt.Errorf("generating a signing key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(priv.Seed()), nil
}

// ParsePrivateKey reads a private key as GenerateKey wrote it.
func ParsePrivateKey(text string) (ed25519.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the signing key is not 32 bytes of base64")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// PublicKeyText returns the public half of priv in the form SigningKey holds.
func PublicKeyText(priv ed25519.PrivateKey) string {
	pub, _ := priv.Public().(ed25519.PublicKey)
	return base64.StdEncoding.EncodeToString(pub)
}

// Sign returns the content of checksums.txt.sig for the bytes of
// checksums.txt: the signature as one line of standard base64.
func Sign(priv ed25519.PrivateKey, checksums []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, checksums)) + "\n"
}

// Verify reports whether signature (the content of checksums.txt.sig) is the
// signature of checksums by the key keyText names (as SigningKey holds it).
func Verify(keyText string, checksums []byte, signature string) error {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keyText))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return ErrNoSigningKey
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signature))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return ErrBadSignature
	}
	if !ed25519.Verify(ed25519.PublicKey(key), checksums, sig) {
		return ErrBadSignature
	}
	return nil
}
