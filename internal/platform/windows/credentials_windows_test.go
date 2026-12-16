package windows

import (
	"bytes"
	"database/sql"
	"errors"
	"testing"

	"sinsulhardworker/internal/store/sqlite"
)

func TestLegacyProviderKeys(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := Credentials{Store: db}
	for old, name := range map[string]string{"openai": OpenAIKey, "gemini": GeminiKey, "flow": FlowToken} {
		if err := c.Save(old, []byte("legacy-"+old)); err != nil {
			t.Fatal(err)
		}
		key, err := c.Load(name)
		if err != nil || string(key) != "legacy-"+old {
			t.Fatal("legacy key missing")
		}
		clear(key)
		if err := c.Delete(name); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Load(name); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("legacy key survived deletion")
		}
	}
}

func TestCredentialStore(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := Credentials{Store: db}
	for _, name := range []string{OpenAIKey, GeminiKey, FlowToken, PocketBaseToken} {
		value := []byte("synthetic-value")
		if err = c.Save(name, value); err != nil {
			t.Fatal(err)
		}
		blob, err := db.Secret(name)
		if err != nil || bytes.Contains(blob, value) {
			t.Fatal("ciphertext storage failed")
		}
		got, err := c.Load(name)
		if err != nil || !bytes.Equal(got, value) {
			t.Fatal("credential read failed")
		}
		clear(got)
		if err = c.Delete(name); err != nil {
			t.Fatal(err)
		}
		if _, err = c.Load(name); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("credential survived deletion")
		}
	}
}
