package gollmauth

import (
	"context"
	"errors"
	"strconv"

	"go.laravel.com/db"

	"app/models"
)

// Provider is the auth.Users implementation registered in
// bootstrap/app.go. It reads the original users table through the
// framework's database connection, so the session guard resolves the
// same accounts the login handler verified with scrypt.
type Provider struct{}

func toModel(u *User) *models.User {
	if u == nil {
		return nil
	}
	return &models.User{
		ID:               u.ID,
		Email:            u.Email,
		PasswordHash:     u.PasswordHash,
		HasLocalPassword: u.HasLocalPassword,
		CreatedAt:        u.CreatedAt,
	}
}

// ToModel converts a gollmauth user record to the app model.
func ToModel(u *User) *models.User { return toModel(u) }

func (Provider) Find(ctx context.Context, id string) (*models.User, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, nil
	}
	u, err := FindByID(ctx, db.From(ctx), n)
	return toModel(u), err
}

func (Provider) FindForLogin(ctx context.Context, login string) (*models.User, error) {
	u, err := FindByEmail(ctx, db.From(ctx), login)
	return toModel(u), err
}

func (Provider) FindByEmail(ctx context.Context, email string) (*models.User, error) {
	u, err := FindByEmail(ctx, db.From(ctx), email)
	return toModel(u), err
}

// UpdatePassword refuses the framework's bcrypt hash: storing it in
// password_hash would break Level B compatibility with the original,
// which verifies scrypt. Password changes go through gollm-api's own
// flow (scrypt), never through Halogen profile/reset pages, which stay
// disabled.
func (Provider) UpdatePassword(_ context.Context, _ *models.User, _ string) error {
	return errors.New("gollmauth: password changes use the scrypt flow, not the framework bcrypt hash")
}

// UpdateRememberToken is a documented no-op: the original users table
// has no remember_token column and remember-me is disabled (see
// models.User.AuthRememberToken). The framework calls this on logout
// to rotate remember tokens; there is nothing to rotate, and the
// sessions row deletion is the real revocation.
func (Provider) UpdateRememberToken(_ context.Context, _ *models.User, _ string) error {
	return nil
}
