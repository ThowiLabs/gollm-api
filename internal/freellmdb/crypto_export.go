package freellmdb

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Exported face of the original's crypto (crypto.go) for the admin
// panel and the /v1 gateway, which encrypt provider keys on save and
// decrypt them per request. Same format, same key precedence.

// LoadEncryptionKey makes the encryption key available outside the
// baseline migration: ENCRYPTION_KEY env first, then the
// .encryption-key file beside the database, then (outside
// production) a freshly generated key written to that file, exactly
// like the original. Production (APP_ENV or NODE_ENV) requires the
// env key. Call it once at boot with the resolved database path.
func LoadEncryptionKey(dbPath string) error {
	if cachedKey != nil {
		return nil
	}
	if envKey := os.Getenv("ENCRYPTION_KEY"); envKey != "" && envKey != placeholderKey {
		key, err := parseHexKey(envKey, "env")
		if err != nil {
			return err
		}
		cachedKey = key
		return nil
	}
	if os.Getenv("APP_ENV") == "production" || !devFallbackAllowed() {
		return fmt.Errorf("ENCRYPTION_KEY is required in production for API key encryption. Set a %d-char hex key. Outside production a local key file is auto-generated next to the database", keyHexLen)
	}
	if dbPath == "" || dbPath == ":memory:" {
		key := make([]byte, keyBytes)
		if _, err := rand.Read(key); err != nil {
			return err
		}
		cachedKey = key
		return nil
	}
	keyFile := filepath.Join(filepath.Dir(dbPath), keyFileName)
	if data, err := os.ReadFile(keyFile); err == nil {
		key, err := parseHexKey(strings.TrimSpace(string(data)), "file")
		if err != nil {
			return err
		}
		cachedKey = key
		return nil
	}
	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := writeKeyFileAtomic(keyFile, hex.EncodeToString(key)); err != nil {
		return err
	}
	cachedKey = key
	return nil
}

// EncryptSecret encrypts a provider key for api_keys storage:
// hex ciphertext, IV and auth tag, the original's format.
func EncryptSecret(text string) (encrypted, iv, authTag string, err error) {
	return encryptSecret(text)
}

// DecryptSecret opens a provider key stored by either implementation.
func DecryptSecret(encrypted, iv, authTag string) (string, error) {
	return decryptSecret(encrypted, iv, authTag)
}

// EncryptionKeyFingerprint is the backup header identity:
// "sha256:" plus the first 16 hex of the key's SHA-256, or "" when
// no key is loaded (the original writes 'none' then).
func EncryptionKeyFingerprint() string {
	return encryptionKeyFingerprint()
}

// MaskKey is the original's display masking: first4 + "..." + last4
// (shorter keys mask harder). Never show a full key in a listing.
func MaskKey(key string) string {
	return maskKey(key)
}
