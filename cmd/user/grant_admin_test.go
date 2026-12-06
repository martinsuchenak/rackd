package user

import (
	"context"
	"testing"

	"github.com/martinsuchenak/rackd/internal/storage"
	"github.com/martinsuchenak/rackd/pkg/model"
)

// An install with no usable admin gets one back: the user is reactivated,
// given the admin role and the change is audited. Running it again changes
// nothing.
func TestGrantAdminRestoresAnAdmin(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewExtendedStorageWithOptions(t.TempDir(), storage.StorageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	alice := &model.User{Username: "alice", Email: "alice@example.com", PasswordHash: "x", IsActive: false}
	if err := store.CreateUser(ctx, alice); err != nil {
		t.Fatal(err)
	}

	res, err := grantAdmin(ctx, store, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !res.roleAdded || !res.reactivated {
		t.Errorf("result = %+v, want the role added and the user reactivated", res)
	}
	got, err := store.GetUserByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsActive || !got.IsAdmin {
		t.Errorf("alice active %v, admin %v; want both", got.IsActive, got.IsAdmin)
	}
	roles, err := store.GetUserRoles(ctx, alice.ID)
	if err != nil || len(roles) != 1 || roles[0].Name != "admin" {
		t.Errorf("alice's roles = %v, %v; want admin", roles, err)
	}

	audited := func() []model.AuditLog {
		t.Helper()
		logs, err := store.ListAuditLogs(ctx, &model.AuditFilter{Resource: "user", ResourceID: alice.ID})
		if err != nil {
			t.Fatal(err)
		}
		return logs
	}
	logs := audited()
	if len(logs) != 1 || logs[0].Action != "grant-admin" || logs[0].Source != "cli" {
		t.Fatalf("audit entries = %+v, want one grant-admin from the cli", logs)
	}

	res, err = grantAdmin(ctx, store, "alice")
	if err != nil || res.roleAdded || res.reactivated {
		t.Errorf("second run = %+v, %v; want no change", res, err)
	}
	if n := len(audited()); n != 1 {
		t.Errorf("second run wrote an audit entry: %d entries", n)
	}

	if _, err := grantAdmin(ctx, store, "nobody"); err == nil {
		t.Error("an unknown user was accepted")
	}
}
