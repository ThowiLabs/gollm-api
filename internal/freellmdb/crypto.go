package freellmdb

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Port of server/src/lib/crypto.ts (original, MIT): AES-256-GCM with a
// 32-byte hex key from ENCRYPTION_KEY or, outside production, a
// .encryption-key file beside the database. IV is 16 random bytes;
// ciphertext, IV and the 16-byte tag are stored hex-encoded in separate
// columns (encrypted_key, iv, auth_tag). Go's standard GCM nonce is 12
// bytes, so NewGCMWithNonceSize(block, 16) is required for byte-level
// compatibility with databases written by the original.

const (
	keyBytes       = 32
	keyHexLen      = keyBytes * 2
	placeholderKey = "your-64-char-hex-key-here"
	keyFileName    = ".encryption-key"
)

var cachedKey []byte

func parseHexKey(value, source string) ([]byte, error) {
	key, err := hex.DecodeString(value)
	if err != nil || len(value) != keyHexLen || len(key) != keyBytes {
		return nil, fmt.Errorf("Invalid ENCRYPTION_KEY (%s): expected %d hex chars (32 bytes), got %d chars", source, keyHexLen, len(value))
	}
	return key, nil
}

func devFallbackAllowed() bool {
	return os.Getenv("NODE_ENV") != "production"
}

func writeKeyFileAtomic(keyFile, hexKey string) error {
	dir := filepath.Dir(keyFile)
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	tmp := filepath.Join(dir, keyFileName+".tmp-"+hex.EncodeToString(suffix))
	if err := os.WriteFile(tmp, []byte(hexKey), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, keyFile)
}

// initEncryptionKey mirrors the original precedence: ENCRYPTION_KEY env,
// then existing key file beside the DB, then a legacy settings row
// (migrated to the file and deleted), then a freshly generated key
// written to the file. In-memory databases keep the settings-row
// behavior. It runs inside the baseline migration transaction; the
// original likewise runs it inside its migration transaction.
func initEncryptionKey(tx *sql.Tx, dbPath string) error {
	if envKey := os.Getenv("ENCRYPTION_KEY"); envKey != "" && envKey != placeholderKey {
		key, err := parseHexKey(envKey, "env")
		if err != nil {
			return err
		}
		cachedKey = key
		return nil
	}
	if !devFallbackAllowed() {
		return fmt.Errorf("ENCRYPTION_KEY is required in production for API key encryption. Set a %d-char hex key. Outside production a local key file is auto-generated next to the database", keyHexLen)
	}

	if dbPath == "" || dbPath == ":memory:" {
		if value, found, err := queryString(tx, "SELECT value FROM settings WHERE key = 'encryption_key'"); err != nil {
			return err
		} else if found {
			key, err := parseHexKey(value, "db")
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
		cachedKey = key
		return exec(tx, "INSERT INTO settings (key, value) VALUES ('encryption_key', ?)", hex.EncodeToString(key))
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

	if value, found, err := queryString(tx, "SELECT value FROM settings WHERE key = 'encryption_key'"); err != nil {
		return err
	} else if found {
		key, err := parseHexKey(value, "db")
		if err != nil {
			return err
		}
		if err := writeKeyFileAtomic(keyFile, hex.EncodeToString(key)); err != nil {
			return err
		}
		cachedKey = key
		enc, iv, tag, err := encryptSecret("roundtrip")
		if err != nil {
			return err
		}
		plain, err := decryptSecret(enc, iv, tag)
		if err != nil || plain != "roundtrip" {
			cachedKey = nil
			return fmt.Errorf("[crypto] Failed to migrate the DB-stored key to a key file: round-trip check failed")
		}
		return exec(tx, "DELETE FROM settings WHERE key = 'encryption_key'")
	}

	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	cachedKey = key
	return writeKeyFileAtomic(keyFile, hex.EncodeToString(key))
}

func gcm() (cipher.AEAD, error) {
	if cachedKey == nil {
		return nil, fmt.Errorf("Encryption key not initialized. Call initEncryptionKey() first.")
	}
	block, err := aes.NewCipher(cachedKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithNonceSize(block, 16)
}

// encryptSecret returns hex ciphertext, IV and auth tag, like the
// original encrypt().
func encryptSecret(text string) (encrypted, iv, authTag string, err error) {
	aead, err := gcm()
	if err != nil {
		return "", "", "", err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", "", "", err
	}
	sealed := aead.Seal(nil, nonce, []byte(text), nil)
	ct, tag := sealed[:len(sealed)-16], sealed[len(sealed)-16:]
	return hex.EncodeToString(ct), hex.EncodeToString(nonce), hex.EncodeToString(tag), nil
}

func decryptSecret(encrypted, iv, authTag string) (string, error) {
	aead, err := gcm()
	if err != nil {
		return "", err
	}
	ct, err := hex.DecodeString(encrypted)
	if err != nil {
		return "", err
	}
	nonce, err := hex.DecodeString(iv)
	if err != nil {
		return "", err
	}
	tag, err := hex.DecodeString(authTag)
	if err != nil {
		return "", err
	}
	if len(tag) != 16 {
		return "", fmt.Errorf("auth tag must be 16 bytes, got %d", len(tag))
	}
	plain, err := aead.Open(nil, nonce, append(ct, tag...), nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// encryptionKeyFingerprint mirrors the original: sha256: plus the first
// 16 hex chars of the key's SHA-256. Empty before init.
func encryptionKeyFingerprint() string {
	if cachedKey == nil {
		return ""
	}
	sum := sha256.Sum256(cachedKey)
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

// maskKey mirrors the original display masking.
func maskKey(key string) string {
	if len(key) < 5 {
		return "****"
	}
	if len(key) <= 8 {
		return "****" + key[len(key)-2:]
	}
	return key[:4] + "..." + key[len(key)-4:]
}
