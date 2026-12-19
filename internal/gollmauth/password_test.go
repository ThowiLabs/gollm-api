package gollmauth_test

import (
	"context"
	"strings"
	"testing"

	"app/internal/gollmauth"
)

func TestChangePassword(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	user, err := gollmauth.CreateUser(ctx, db, "demo", "demo")
	if err != nil {
		t.Fatal(err)
	}
	keep, err := gollmauth.CreateSession(ctx, db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := gollmauth.CreateSession(ctx, db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gollmauth.ChangePassword(ctx, db, user.ID, "wrong", "new-password-1", keep); err != gollmauth.ErrWrongCurrentPassword {
		t.Fatalf("wrong current: got %v", err)
	}
	revoked, err := gollmauth.ChangePassword(ctx, db, user.ID, "demo", "new-password-1", keep)
	if err != nil {
		t.Fatal(err)
	}
	if revoked != 1 {
		t.Fatalf("revoked %d, want 1", revoked)
	}
	if s, _ := gollmauth.ValidateSession(ctx, db, keep); s == nil {
		t.Fatal("current session was revoked")
	}
	if s, _ := gollmauth.ValidateSession(ctx, db, other); s != nil {
		t.Fatal("other session survived")
	}
	if u, _ := gollmauth.VerifyCredentials(ctx, db, "demo", "new-password-1"); u == nil {
		t.Fatal("new password does not verify")
	}
	if u, _ := gollmauth.VerifyCredentials(ctx, db, "demo", "demo"); u != nil {
		t.Fatal("old password still verifies")
	}
	stored, err := gollmauth.FindByID(ctx, db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(stored.PasswordHash, "$")
	if len(parts) != 3 || parts[0] != "scrypt" || len(parts[1]) != 32 || len(parts[2]) != 128 {
		t.Fatalf("hash not in original format: %q", stored.PasswordHash)
	}
}
