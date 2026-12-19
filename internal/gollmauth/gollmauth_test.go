package gollmauth_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"app/internal/gollmauth"
)

// Node vector: crypto.scryptSync('correct horse battery staple',
// Buffer.from('00112233445566778899aabbccddeeff','hex'), 64) with the
// original's format. If Go verifies this, Go and Node hashes are
// interchangeable in both directions (same KDF, same parameters).
const nodeHash = "scrypt$00112233445566778899aabbccddeeff$fcd5a58d5301bbc44e90fc9a53f156134baee795eb7735ed6473da86e34ba93009476236665814fe08f7bd38ad1f5a2709832fb447b93b94e1a4a94dc5d1442e"

func TestVerifyNodeHash(t *testing.T) {
	if !gollmauth.VerifyPassword("correct horse battery staple", nodeHash) {
		t.Fatal("Go did not verify the Node scrypt hash")
	}
	if gollmauth.VerifyPassword("wrong password", nodeHash) {
		t.Fatal("Go verified a wrong password against the Node hash")
	}
}

func TestHashRoundtripAndFormat(t *testing.T) {
	hash, err := gollmauth.HashPassword("s3cret-password")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 3 || parts[0] != "scrypt" || len(parts[1]) != 32 || len(parts[2]) != 128 {
		t.Fatalf("unexpected hash format: %q", hash)
	}
	if !gollmauth.VerifyPassword("s3cret-password", hash) {
		t.Fatal("roundtrip verify failed")
	}
	if gollmauth.VerifyPassword("other", hash) {
		t.Fatal("wrong password verified")
	}
	for _, bad := range []string{"", "bcrypt$abc", "scrypt$zz$00", "scrypt$00$"} {
		if gollmauth.VerifyPassword("s3cret-password", bad) {
			t.Fatalf("malformed hash %q verified", bad)
		}
	}
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// The original's DDL for the two tables (see freellm-fresh.db).
	for _, ddl := range []string{
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			email TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT (datetime('now')),
			has_local_password INTEGER NOT NULL DEFAULT 1)`,
		`CREATE TABLE sessions (
			token_hash TEXT PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			expires_at_ms INTEGER NOT NULL,
			created_at TEXT NOT NULL DEFAULT (datetime('now')),
			auth_source TEXT NOT NULL DEFAULT 'password',
			reauthenticated_at_ms INTEGER)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestUserAndSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)

	user, err := gollmauth.CreateUser(ctx, db, "  Admin@Example.COM ", "s3cret-password")
	if err != nil {
		t.Fatal(err)
	}
	if user.Email != "admin@example.com" {
		t.Fatalf("email not normalized: %q", user.Email)
	}
	if _, err := gollmauth.CreateUser(ctx, db, "admin@example.com", "whatever123"); err != gollmauth.ErrEmailTaken {
		t.Fatalf("duplicate email: got %v", err)
	}

	if u, err := gollmauth.VerifyCredentials(ctx, db, "ADMIN@example.com", "s3cret-password"); err != nil || u == nil {
		t.Fatalf("valid credentials rejected: %v %v", u, err)
	}
	if u, _ := gollmauth.VerifyCredentials(ctx, db, "admin@example.com", "nope"); u != nil {
		t.Fatal("wrong password accepted")
	}
	if u, _ := gollmauth.VerifyCredentials(ctx, db, "ghost@example.com", "s3cret-password"); u != nil {
		t.Fatal("unknown email accepted")
	}

	before := time.Now().UnixMilli()
	token, err := gollmauth.CreateSession(ctx, db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 64 {
		t.Fatalf("token length %d, want 64 hex", len(token))
	}
	session, err := gollmauth.ValidateSession(ctx, db, token)
	if err != nil || session == nil {
		t.Fatalf("fresh session did not validate: %v", err)
	}
	if session.User.ID != user.ID || session.AuthSource != "password" {
		t.Fatalf("unexpected session: %+v", session)
	}
	wantExpiry := before + gollmauth.SessionTTL.Milliseconds()
	if diff := session.ExpiresAtMs - wantExpiry; diff < 0 || diff > 5000 {
		t.Fatalf("expiry %d, want ~%d (30 days)", session.ExpiresAtMs, wantExpiry)
	}

	// Only the SHA-256 is stored, never the raw token.
	var stored string
	if err := db.QueryRow("SELECT token_hash FROM sessions").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != gollmauth.HashToken(token) || stored == token {
		t.Fatal("sessions row does not hold sha256(token)")
	}

	// Expiry: move the row into the past; validation must fail and
	// delete the row, like the original.
	if _, err := db.Exec("UPDATE sessions SET expires_at_ms = ?", before-1000); err != nil {
		t.Fatal(err)
	}
	if s, err := gollmauth.ValidateSession(ctx, db, token); err != nil || s != nil {
		t.Fatalf("expired session validated: %v %v", s, err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired row not deleted: count=%d err=%v", count, err)
	}

	// Revocation: delete ends the session immediately.
	token2, err := gollmauth.CreateSession(ctx, db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := gollmauth.DeleteSession(ctx, db, token2); err != nil {
		t.Fatal(err)
	}
	if s, _ := gollmauth.ValidateSession(ctx, db, token2); s != nil {
		t.Fatal("revoked session still validates")
	}
}

func TestPasswordlessAccountCannotLogin(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	hash, err := gollmauth.HashPassword("known-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		"INSERT INTO users (email, password_hash, has_local_password) VALUES (?, ?, 0)",
		"oidc@example.com", hash); err != nil {
		t.Fatal(err)
	}
	if u, _ := gollmauth.VerifyCredentials(ctx, db, "oidc@example.com", "known-password"); u != nil {
		t.Fatal("has_local_password=0 account logged in with a password")
	}
}

func TestLimiterLockout(t *testing.T) {
	limiter := gollmauth.NewLimiter()
	for i := 0; i < gollmauth.MaxLoginAttempts-1; i++ {
		limiter.RecordFailure("Admin@Example.com", "203.0.113.7")
		if limiter.LockedFor("admin@example.com", "203.0.113.7") != 0 {
			t.Fatalf("locked after %d failures", i+1)
		}
	}
	limiter.RecordFailure(" admin@example.com ", "203.0.113.7")
	locked := limiter.LockedFor("admin@example.com", "203.0.113.7")
	if locked <= 14*time.Minute || locked > gollmauth.LoginLockout {
		t.Fatalf("lockout remaining %v, want ~15m", locked)
	}
	// A different IP is a different bucket.
	if limiter.LockedFor("admin@example.com", "198.51.100.9") != 0 {
		t.Fatal("lockout leaked across IPs")
	}
	limiter.Clear("admin@example.com", "203.0.113.7")
	if limiter.LockedFor("admin@example.com", "203.0.113.7") != 0 {
		t.Fatal("Clear did not unlock")
	}
}
