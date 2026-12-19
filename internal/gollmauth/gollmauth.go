// Package gollmauth implements dashboard login on top of the original
// FreeLLMAPI users/sessions tables, byte-compatible with the original
// (server/src/lib/password.ts and server/src/services/auth.ts at the
// pinned commit c40b958, MIT):
//
//   - passwords: scrypt, format scrypt$saltHex$hashHex, 16-byte salt,
//     64-byte key, Node scryptSync default parameters (N=16384, r=8,
//     p=1), constant-time comparison;
//   - sessions: 32 random bytes as hex token, only its SHA-256 hex is
//     stored in sessions.token_hash, 30-day TTL in expires_at_ms,
//     auth_source 'password';
//   - emails are normalized with trim + lowercase, the one spelling
//     the database is keyed on.
//
// The framework's own auth (bcrypt hashes, remember tokens) cannot be
// used against these tables, so login is verified here and then
// bridged into the framework guard with auth.Login. The sessions table
// stays the source of truth: revoking or expiring a row ends the
// login on the next request (see Middleware).
package gollmauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
)

// CookieName carries the raw session token. The database only ever
// holds its SHA-256.
const CookieName = "gollm_session"

// SessionTTL matches the original's SESSION_TTL_MS (30 days).
const SessionTTL = 30 * 24 * time.Hour

const (
	scryptN       = 16384 // Node crypto.scryptSync default
	scryptR       = 8
	scryptP       = 1
	scryptKeyLen  = 64
	scryptSaltLen = 16
	tokenBytes    = 32
)

// Querier is satisfied by *sql.DB (commands, tests) and by the
// framework's *db.DB (handlers, provider), so the same code runs in
// both worlds against the same SQLite file.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// User is one row of the original users table.
type User struct {
	ID               int64
	Email            string
	PasswordHash     string
	HasLocalPassword bool
	CreatedAt        string
}

// Session is a validated sessions row joined with its user, mirroring
// the original's SessionUser.
type Session struct {
	User                User
	AuthSource          string
	ExpiresAtMs         int64
	ReauthenticatedAtMs *int64
}

var ErrEmailTaken = errors.New("gollmauth: an account with that email already exists")

// NormalizeEmail is the original's normalizeEmail: trim + lowercase.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// validUsername accepts a plain username or an email-shaped login.
func validUsername(s string) bool {
	if len(s) < 3 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '@' || c == '-':
		default:
			return false
		}
	}
	return true
}

// HashPassword returns scrypt$saltHex$hashHex exactly as the
// original's hashPassword does.
func HashPassword(password string) (string, error) {
	salt := make([]byte, scryptSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptKeyLen)
	if err != nil {
		return "", err
	}
	return "scrypt$" + hex.EncodeToString(salt) + "$" + hex.EncodeToString(key), nil
}

// VerifyPassword mirrors the original's verifyPassword, including
// deriving at the stored hash length and comparing in constant time.
func VerifyPassword(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 3 || parts[0] != "scrypt" {
		return false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(parts[2])
	if err != nil || len(expected) == 0 {
		return false
	}
	actual, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// HashToken is the original's hashSessionToken: SHA-256 hex.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

const userColumns = "id, email, password_hash, has_local_password, created_at"

func scanUser(row *sql.Row) (*User, error) {
	var u User
	var hasLocal int64
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &hasLocal, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.HasLocalPassword = hasLocal != 0
	return &u, nil
}

// FindByID returns the user with that id, or nil, nil.
func FindByID(ctx context.Context, q Querier, id int64) (*User, error) {
	return scanUser(q.QueryRowContext(ctx,
		"SELECT "+userColumns+" FROM users WHERE id = ?", id))
}

// FindByEmail returns the user with that (normalized) email, or nil, nil.
func FindByEmail(ctx context.Context, q Querier, email string) (*User, error) {
	return scanUser(q.QueryRowContext(ctx,
		"SELECT "+userColumns+" FROM users WHERE email = ?", NormalizeEmail(email)))
}

// CreateUser inserts a local-password user, like the original's
// createUser. The login name is a username (an email works too): it
// is stored normalized in the original users.email column. It fails
// with ErrEmailTaken when the username exists.
func CreateUser(ctx context.Context, q Querier, email, password string) (*User, error) {
	normalized := NormalizeEmail(email)
	if !validUsername(normalized) {
		return nil, fmt.Errorf("gollmauth: %q is not a valid username (3-64 chars: letters, digits, . _ @ -)", email)
	}
	existing, err := FindByEmail(ctx, q, normalized)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrEmailTaken
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	res, err := q.ExecContext(ctx,
		"INSERT INTO users (email, password_hash, has_local_password) VALUES (?, ?, 1)",
		normalized, hash)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return FindByID(ctx, q, id)
}

// VerifyCredentials mirrors the original: unknown email, an account
// without a local password (OIDC-provisioned), and a wrong password
// are all the same nil, nil failure.
func VerifyCredentials(ctx context.Context, q Querier, email, password string) (*User, error) {
	u, err := FindByEmail(ctx, q, email)
	if err != nil || u == nil {
		return nil, err
	}
	if !u.HasLocalPassword || !VerifyPassword(password, u.PasswordHash) {
		return nil, nil
	}
	return u, nil
}

// CreateSession mints a session row and returns the raw token; only
// its SHA-256 is persisted, with the original's 30-day expiry.
func CreateSession(ctx context.Context, q Querier, userID int64) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	expires := time.Now().Add(SessionTTL).UnixMilli()
	if _, err := q.ExecContext(ctx,
		"INSERT INTO sessions (token_hash, user_id, expires_at_ms, auth_source) VALUES (?, ?, ?, 'password')",
		HashToken(token), userID, expires); err != nil {
		return "", err
	}
	return token, nil
}

// ValidateSession resolves a raw token to its session and user. An
// expired row is deleted and reported as no session, exactly like the
// original's validateSession.
func ValidateSession(ctx context.Context, q Querier, token string) (*Session, error) {
	if token == "" {
		return nil, nil
	}
	var s Session
	var hasLocal int64
	var reauth sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT s.expires_at_ms, s.auth_source, s.reauthenticated_at_ms,
		       u.id, u.email, u.password_hash, u.has_local_password, u.created_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, HashToken(token)).Scan(
		&s.ExpiresAtMs, &s.AuthSource, &reauth,
		&s.User.ID, &s.User.Email, &s.User.PasswordHash, &hasLocal, &s.User.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.ExpiresAtMs < time.Now().UnixMilli() {
		if _, err := q.ExecContext(ctx,
			"DELETE FROM sessions WHERE token_hash = ?", HashToken(token)); err != nil {
			return nil, err
		}
		return nil, nil
	}
	s.User.HasLocalPassword = hasLocal != 0
	if reauth.Valid {
		s.ReauthenticatedAtMs = &reauth.Int64
	}
	if s.AuthSource != "oidc" && s.AuthSource != "desktop" {
		s.AuthSource = "password"
	}
	return &s, nil
}

// DeleteSession revokes the session behind a raw token (logout).
func DeleteSession(ctx context.Context, q Querier, token string) error {
	if token == "" {
		return nil
	}
	_, err := q.ExecContext(ctx,
		"DELETE FROM sessions WHERE token_hash = ?", HashToken(token))
	return err
}
