package windows

import (
	"bytes"
	"testing"
)

func TestDPAPI(t *testing.T) {
	plain := []byte("synthetic-test-value")
	blob, err := Protect(plain)
	if err != nil || bytes.Equal(blob, plain) {
		t.Fatal("protect failed", err)
	}
	recovered, err := Unprotect(blob)
	if err != nil || !bytes.Equal(plain, recovered) {
		t.Fatal("decrypt failed", err)
	}
	blob[len(blob)-1] ^= 1
	if _, err = Unprotect(blob); err == nil {
		t.Fatal("accepted altered credential")
	}
}
