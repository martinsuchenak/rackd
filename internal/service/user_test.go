package service

import (
	"errors"
	"testing"

	"github.com/martinsuchenak/rackd/internal/auth"
	"github.com/martinsuchenak/rackd/pkg/model"
)

func TestUserService_UpdateSelfAllowsUsernameChangeWithoutUsersUpdatePermission(t *testing.T) {
	store := newServiceTestStorage()
	store.users["user-1"] = &model.User{
		ID:       "user-1",
		Username: "before",
		Email:    "before@example.com",
		IsActive: true,
	}

	svc := &UserService{store: store}

	resp, err := svc.Update(userContext("user-1"), "user-1", &model.UpdateUserRequest{
		Username: "after",
		Email:    "after@example.com",
	})
	if err != nil {
		t.Fatalf("Update returned unexpected error: %v", err)
	}
	if resp.Username != "after" {
		t.Fatalf("expected updated username %q, got %q", "after", resp.Username)
	}
	if store.updatedUser == nil || store.updatedUser.Username != "after" {
		t.Fatalf("expected UpdateUser to persist updated username, got %#v", store.updatedUser)
	}
}

func TestUserService_UpdateRejectsDuplicateUsername(t *testing.T) {
	store := newServiceTestStorage()
	store.users["user-1"] = &model.User{ID: "user-1", Username: "alice", Email: "alice@example.com", IsActive: true}
	store.users["user-2"] = &model.User{ID: "user-2", Username: "bob", Email: "bob@example.com", IsActive: true}

	svc := &UserService{store: store}

	_, err := svc.Update(userContext("user-1"), "user-1", &model.UpdateUserRequest{Username: "bob"})
	if err == nil {
		t.Fatal("expected duplicate username validation error, got nil")
	}
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	var validationErrs ValidationErrors
	if !errors.As(err, &validationErrs) {
		t.Fatalf("expected ValidationErrors, got %T", err)
	}
	if len(validationErrs) != 1 || validationErrs[0].Field != "username" {
		t.Fatalf("expected username validation error, got %#v", validationErrs)
	}
}

func TestUserService_ChangePasswordInvalidatesSessions(t *testing.T) {
	store := newServiceTestStorage()
	passwordHash, err := auth.HashPassword("old-password")
	if err != nil {
		t.Fatalf("HashPassword returned unexpected error: %v", err)
	}
	store.users["user-1"] = &model.User{
		ID:           "user-1",
		Username:     "alice",
		Email:        "alice@example.com",
		PasswordHash: passwordHash,
		IsActive:     true,
	}
	sessions := &stubSessionInvalidator{}
	svc := &UserService{store: store, sessions: sessions}

	err = svc.ChangePassword(userContext("user-1"), "user-1", &model.ChangePasswordRequest{
		OldPassword: "old-password",
		NewPassword: "new-password",
	})
	if err != nil {
		t.Fatalf("ChangePassword returned unexpected error: %v", err)
	}
	if len(sessions.invalidated) != 1 || sessions.invalidated[0] != "user-1" {
		t.Fatalf("expected sessions to be invalidated for user-1, got %#v", sessions.invalidated)
	}
	if verifyErr := auth.VerifyPassword(store.users["user-1"].PasswordHash, "new-password"); verifyErr != nil {
		t.Fatalf("expected stored password hash to match new password: %v", verifyErr)
	}
}

// A username ends up in audit logs and their CSV export, so it may not hold
// characters that break a row or disguise the name (Strix vuln-0001).
func TestUsernameRejectsControlAndFormattingCharacters(t *testing.T) {
	for _, name := range []string{
		"", " alice", "alice ", "lowpriv1\r=cmd|' /C calc'!A0", "a\nb", "a\tb", "a\x00b", "a\x7fb",
		"a\u0085b", "a\u2028b", "a\u2029b", "admin\u202enimda", "a\u200bb",
	} {
		if usernameProblem(name) == "" {
			t.Errorf("username %q accepted", name)
		}
	}
	for _, name := range []string{"alice", "alice.smith", "j-doe_2", "Zoë", "user@example.com", "two words"} {
		if msg := usernameProblem(name); msg != "" {
			t.Errorf("username %q refused: %s", name, msg)
		}
	}

	store := newServiceTestStorage()
	store.users["user-1"] = &model.User{ID: "user-1", Username: "alice", Email: "alice@example.com", IsActive: true}
	svc := &UserService{store: store}
	_, err := svc.Update(userContext("user-1"), "user-1", &model.UpdateUserRequest{Username: "alice\r=1+1"})
	if !errors.Is(err, ErrValidation) || store.updatedUser != nil {
		t.Fatalf("self rename to a CR username: %v (saved: %v); want a validation error", err, store.updatedUser != nil)
	}
	store.setPermission("user-1", "users", "create", true)
	_, err = svc.Create(userContext("user-1"), &model.CreateUserRequest{Username: "bob\u2028=1", Email: "b@example.com", Password: "password123"})
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("create with a line separator: %v; want a validation error", err)
	}
}
