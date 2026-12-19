package gollmauth

import (
	"context"
	"errors"
)

// ErrWrongCurrentPassword: the current password did not verify.
var ErrWrongCurrentPassword = errors.New("gollmauth: current password does not match")

// ErrEmptyNewPassword: the new password was empty.
var ErrEmptyNewPassword = errors.New("gollmauth: new password is empty")

// ChangePassword verifies the current password against the original
// users row, stores a fresh scrypt hash in the original format and
// revokes every other session of the user in the original sessions
// table, keeping keepToken's session (the one making the change)
// alive. It returns how many sessions were revoked. Passwords are
// never logged.
func ChangePassword(ctx context.Context, q Querier, userID int64, currentPassword, newPassword, keepToken string) (int64, error) {
	if newPassword == "" {
		return 0, ErrEmptyNewPassword
	}
	user, err := FindByID(ctx, q, userID)
	if err != nil {
		return 0, err
	}
	if user == nil || !user.HasLocalPassword || !VerifyPassword(currentPassword, user.PasswordHash) {
		return 0, ErrWrongCurrentPassword
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return 0, err
	}
	if _, err := q.ExecContext(ctx,
		"UPDATE users SET password_hash = ?, has_local_password = 1 WHERE id = ?", hash, userID); err != nil {
		return 0, err
	}
	res, err := q.ExecContext(ctx,
		"DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?", userID, HashToken(keepToken))
	if err != nil {
		return 0, err
	}
	revoked, _ := res.RowsAffected()
	return revoked, nil
}
