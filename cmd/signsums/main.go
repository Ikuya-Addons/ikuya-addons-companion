// signsums makes and uses the key a release's checksums are signed with. The
// companion trusts a release's checksums.txt only when checksums.txt.sig is
// its signature by the key the companion was built with (update.SigningKey).
//
//	signsums keygen          print a new private key (keep it secret) and its public half
//	signsums pubkey          print the public half of the key in COMPANION_SIGNING_KEY
//	signsums sign <file>     write <file>.sig, the signature of <file> by that key
//	signsums verify <file>   check <file>.sig against <file> and that key
//
// The private key is read only from the environment variable
// COMPANION_SIGNING_KEY, never from an argument, so it does not end up in a
// shell history or a process list.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/update"
)

const keyVar = "COMPANION_SIGNING_KEY"

func main() {
	if err := run(os.Args[1:], os.Getenv(keyVar), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "signsums:", err)
		os.Exit(1)
	}
}

func run(args []string, key string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: signsums keygen | pubkey | sign <file> | verify <file>")
	}
	if args[0] == "keygen" {
		private, err := update.GenerateKey()
		if err != nil {
			return err
		}
		priv, err := update.ParsePrivateKey(private)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "private key (the %s secret, shown once, keep it safe):\n%s\n\n", keyVar, private)
		_, _ = fmt.Fprintf(out, "public key:\n%s\n", update.PublicKeyText(priv))
		return nil
	}

	if key == "" {
		return fmt.Errorf("%s is not set", keyVar)
	}
	priv, err := update.ParsePrivateKey(key)
	if err != nil {
		return err
	}
	switch {
	case args[0] == "pubkey" && len(args) == 1:
		_, err := fmt.Fprintln(out, update.PublicKeyText(priv))
		return err
	case args[0] == "sign" && len(args) == 2:
		data, err := os.ReadFile(args[1])
		if err != nil {
			return fmt.Errorf("reading the file to sign: %w", err)
		}
		if err := os.WriteFile(args[1]+".sig", []byte(update.Sign(priv, data)), 0o644); err != nil {
			return fmt.Errorf("writing the signature: %w", err)
		}
		return nil
	case args[0] == "verify" && len(args) == 2:
		data, err := os.ReadFile(args[1])
		if err != nil {
			return fmt.Errorf("reading the signed file: %w", err)
		}
		sig, err := os.ReadFile(args[1] + ".sig")
		if err != nil {
			return fmt.Errorf("reading the signature: %w", err)
		}
		return update.Verify(update.PublicKeyText(priv), data, string(sig))
	}
	return errors.New("usage: signsums keygen | pubkey | sign <file> | verify <file>")
}
