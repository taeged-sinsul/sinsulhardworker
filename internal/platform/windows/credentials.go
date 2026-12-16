package windows

import (
	"database/sql"
	"errors"

	syncengine "sinsulhardworker/internal/sync"
)

// SecretStore persists only DPAPI ciphertext. SQLite implements this interface.
type SecretStore interface {
	SaveSecret(name string, blob []byte) error
	Secret(name string) ([]byte, error)
	DeleteSecret(name string) error
}

const (
	OpenAIKey       = "openai_api_key"
	GeminiKey       = "gemini_api_key"
	FlowToken       = "flow_api_key"
	PocketBaseToken = syncengine.TokenSecretKey
)

type Credentials struct{ Store SecretStore }

// Earlier releases used the provider ID itself as the secret name.
func legacyKey(name string) string {
	switch name {
	case OpenAIKey:
		return "openai"
	case FlowToken:
		return "flow"
	case GeminiKey:
		return "gemini"
	}
	return ""
}

func (c Credentials) Save(name string, plain []byte) error {
	blob, err := Protect(plain)
	if err != nil {
		return err
	}
	if err = c.Store.SaveSecret(name, blob); err != nil {
		return err
	}
	if legacy := legacyKey(name); legacy != "" {
		return c.Store.DeleteSecret(legacy)
	}
	return nil
}

// Load returns a caller-owned buffer. Clear it after use.
func (c Credentials) Load(name string) ([]byte, error) {
	blob, err := c.Store.Secret(name)
	if legacy := legacyKey(name); legacy != "" && errors.Is(err, sql.ErrNoRows) {
		blob, err = c.Store.Secret(legacy)
	}
	if err != nil {
		return nil, err
	}
	return Unprotect(blob)
}

func (c Credentials) Delete(name string) error {
	if legacy := legacyKey(name); legacy != "" {
		if err := c.Store.DeleteSecret(legacy); err != nil {
			return err
		}
	}
	return c.Store.DeleteSecret(name)
}
