package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func TestGenerateKeys(t *testing.T) {
	t.Chdir(t.TempDir())
	var out strings.Builder
	if err := generateKeys(&out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out.String(), "\n")
	if len(lines) != 3 || lines[2] != "" {
		t.Fatal("expected exactly two key assignments")
	}
	seed, ok := strings.CutPrefix(lines[0], "RELEASE_SIGNING_PRIVATE_KEY=")
	raw, err := base64.StdEncoding.Strict().DecodeString(seed)
	if !ok || err != nil || len(raw) != ed25519.SeedSize {
		t.Fatal("invalid seed")
	}
	pub := ed25519.NewKeyFromSeed(raw).Public().(ed25519.PublicKey)
	if lines[1] != "RELEASE_SIGNING_PUBLIC_KEY="+base64.StdEncoding.EncodeToString(pub) {
		t.Fatal("public key mismatch")
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Fatal("unexpected key files", err)
	}
}

func TestSign(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	message := []byte("manifest")
	for _, key := range [][]byte{priv, priv.Seed()} {
		sig, err := sign(message, base64.StdEncoding.EncodeToString(key))
		if err != nil || !ed25519.Verify(pub, message, sig) {
			t.Fatal(err)
		}
	}
	if _, err := sign(message, "invalid"); err == nil {
		t.Fatal("accepted invalid signing key")
	}
}

func TestReleaseSignature(t *testing.T) {
	t.Chdir(t.TempDir())
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("manifest.json", []byte(`{"version":"v1.0.0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELEASE_SIGNING_PRIVATE_KEY", "")
	if run(false) == nil {
		t.Fatal("signed without private key")
	}
	t.Setenv("RELEASE_SIGNING_PRIVATE_KEY", base64.StdEncoding.EncodeToString(priv))
	if err := run(false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELEASE_SIGNING_PRIVATE_KEY", "")
	for _, invalid := range []string{"", "invalid", base64.StdEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize))} {
		t.Setenv("RELEASE_SIGNING_PUBLIC_KEY", invalid)
		if run(true) == nil {
			t.Fatal("verified with missing, malformed or mismatched public key")
		}
	}
	t.Setenv("RELEASE_SIGNING_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))
	if err := run(true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("manifest.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if run(true) == nil {
		t.Fatal("verified modified manifest")
	}
}
