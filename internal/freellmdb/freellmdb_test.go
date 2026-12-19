package freellmdb

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"testing"
)

func TestRunFreshIdempotentAndResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "freeapi.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	applied, err := Run(context.Background(), db, path, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 20 {
		t.Fatalf("limit run applied %d, want 20", len(applied))
	}
	if _, err := db.Exec("INSERT INTO settings (key, value) VALUES ('dummy_marker', 'keep-me')"); err != nil {
		t.Fatal(err)
	}

	applied, err = Run(context.Background(), db, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != len(All)-20 {
		t.Fatalf("resume applied %d, want %d", len(applied), len(All)-20)
	}

	applied, err = Run(context.Background(), db, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 0 {
		t.Fatalf("idempotent run applied %d, want 0", len(applied))
	}

	var marker string
	if err := db.QueryRow("SELECT value FROM settings WHERE key = 'dummy_marker'").Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != "keep-me" {
		t.Fatalf("dummy row lost: %q", marker)
	}

	statuses, err := Statuses(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 64 {
		t.Fatalf("statuses %d, want 64", len(statuses))
	}
	for _, s := range statuses {
		if !s.Applied {
			t.Fatalf("pending after full run: %s", s.Filename)
		}
	}
	if statuses[0].Filename != "20260101_000000_legacy_baseline.ts" ||
		statuses[63].Filename != "20261216_000001_tombstone_catalog_ack.ts" {
		t.Fatalf("unexpected order: %s ... %s", statuses[0].Filename, statuses[63].Filename)
	}

	var models int
	if err := db.QueryRow("SELECT COUNT(*) FROM models").Scan(&models); err != nil {
		t.Fatal(err)
	}
	if models != 108 {
		t.Fatalf("seeded models %d, want 108 (pinned reference c40b958)", models)
	}
}

// TestDecryptOriginalVector decrypts a ciphertext produced by Node's
// crypto.createCipheriv('aes-256-gcm', key, iv16) exactly as the
// original lib/crypto.ts does.
func TestDecryptOriginalVector(t *testing.T) {
	key, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	if err != nil {
		t.Fatal(err)
	}
	cachedKey = key
	plain, err := decryptSecret("59c80ec87dbeb95bb5fb7cc58266", "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", "b2319ca931f1436278550e5c7a9177e1")
	if err != nil {
		t.Fatal(err)
	}
	if plain != "sk-test-vector" {
		t.Fatalf("plain %q", plain)
	}
	enc, iv, tag, err := encryptSecret("roundtrip")
	if err != nil {
		t.Fatal(err)
	}
	back, err := decryptSecret(enc, iv, tag)
	if err != nil || back != "roundtrip" {
		t.Fatalf("roundtrip %q err %v", back, err)
	}
}
