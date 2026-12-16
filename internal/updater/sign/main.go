// Command sign creates a raw detached Ed25519 signature for the release workflow.
// RELEASE_SIGNING_PRIVATE_KEY is a standard base64 encoded seed or private key.
package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

func sign(manifest []byte, encoded string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	defer clear(key)
	if err != nil || len(key) != ed25519.SeedSize && len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid Ed25519 signing key")
	}
	private := ed25519.NewKeyFromSeed(key[:ed25519.SeedSize])
	defer clear(private)
	if len(key) == ed25519.PrivateKeySize && !bytes.Equal(private, key) {
		return nil, errors.New("inconsistent Ed25519 signing key")
	}
	return ed25519.Sign(private, manifest), nil
}

func run(verify bool) error {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		return err
	}
	if verify {
		key, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("RELEASE_SIGNING_PUBLIC_KEY"))
		if err != nil || len(key) != ed25519.PublicKeySize {
			return errors.New("invalid Ed25519 public key")
		}
		sig, err := os.ReadFile("manifest.json.sig")
		if err != nil {
			return err
		}
		if !ed25519.Verify(key, data, sig) {
			return errors.New("manifest signature verification failed")
		}
		return nil
	}
	sig, err := sign(data, os.Getenv("RELEASE_SIGNING_PRIVATE_KEY"))
	if err != nil {
		return err
	}
	return os.WriteFile("manifest.json.sig", sig, 0600)
}

func generateKeys(w io.Writer) error {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	defer clear(private)
	seed := private.Seed()
	defer clear(seed)
	_, err = fmt.Fprintf(w, "RELEASE_SIGNING_PRIVATE_KEY=%s\nRELEASE_SIGNING_PUBLIC_KEY=%s\n",
		base64.StdEncoding.EncodeToString(seed), base64.StdEncoding.EncodeToString(public))
	return err
}

func main() {
	keygen := flag.Bool("keygen", false, "print a new Ed25519 seed and public key to stdout")
	verify := flag.Bool("verify", false, "verify manifest.json.sig with RELEASE_SIGNING_PUBLIC_KEY")
	flag.Parse()
	var err error
	switch {
	case *keygen && *verify:
		err = errors.New("-keygen and -verify cannot be combined")
	case *keygen:
		err = generateKeys(os.Stdout)
	default:
		err = run(*verify)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
