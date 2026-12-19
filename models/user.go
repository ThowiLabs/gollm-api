package models

import (
	"context"
	"strconv"

	"go.laravel.com/auth"
)

// User maps the original FreeLLMAPI users table (Level B database
// equality, PROYECTO.md sections 11 and 14):
//
//	users(id, email UNIQUE, password_hash, created_at, has_local_password)
//
// PasswordHash holds the original's scrypt format
// (scrypt$saltHex$hashHex), never bcrypt. There is no name, no
// email_verified_at and no remember_token column in that table; the
// panel shows the email as the user's name.
type User struct {
	ID               int64  `json:"id"`
	Email            string `json:"email"`
	PasswordHash     string `json:"-"`
	HasLocalPassword bool   `json:"has_local_password"`
	CreatedAt        string `json:"created_at"`
}

var _ auth.Authenticatable = User{}

// TableName names the original's table for framework model queries.
func (User) TableName() string { return "users" }

func (u User) AuthIdentifier() string {
	return strconv.FormatInt(u.ID, 10)
}

// AuthPassword returns the scrypt hash. The framework only signs it
// into the session as a fingerprint (so a password change invalidates
// other sessions); it never verifies logins here, because auth.Attempt
// expects bcrypt. Login verification is gollmauth.VerifyPassword.
func (u User) AuthPassword() string {
	return u.PasswordHash
}

// AuthRememberToken is always empty: the original table has no
// remember_token column, so remember-me stays disabled. The durable
// credential is the original sessions row behind the gollm_session
// cookie (30 days), not a framework remember cookie.
func (u User) AuthRememberToken() string {
	return ""
}

func CurrentUser(ctx context.Context) *User {
	return auth.User[User](ctx)
}
