package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/martinsuchenak/rackd/pkg/model"
)

func newAdmin(t *testing.T, s *SQLiteStorage, name string) *model.User {
	t.Helper()
	ctx := context.Background()
	u := &model.User{Username: name, Email: name + "@example.test", PasswordHash: "x", IsActive: true}
	if err := s.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	role, err := s.GetRoleByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AssignRoleToUser(ctx, u.ID, role.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

func activeAdmins(t *testing.T, s *SQLiteStorage) int {
	t.Helper()
	n, err := countActiveAdmins(context.Background(), s.q)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Each way of removing an admin refuses to remove the last one.
func TestStorageKeepsAnActiveAdmin(t *testing.T) {
	s := newTestStorage(t)
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	role, err := s.GetRoleByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	only := newAdmin(t, s, "only")

	inactive := *only
	inactive.IsActive = false
	for what, err := range map[string]error{
		"deactivate":  s.UpdateUser(ctx, &inactive),
		"delete":      s.DeleteUser(ctx, only.ID),
		"remove role": s.RemoveRoleFromUser(ctx, only.ID, role.ID),
	} {
		if !errors.Is(err, ErrLastAdmin) {
			t.Errorf("%s the only admin: %v, want ErrLastAdmin", what, err)
		}
	}
	if got, err := s.GetUser(ctx, only.ID); err != nil || !got.IsActive || !got.IsAdmin {
		t.Fatalf("only admin after refused changes: %+v, %v", got, err)
	}

	// Other users, and admins while another remains, are unaffected.
	other := newAdmin(t, s, "other")
	if err := s.RemoveRoleFromUser(ctx, other.ID, role.ID); err != nil {
		t.Errorf("demoting one of two admins: %v", err)
	}
	if err := s.DeleteUser(ctx, other.ID); err != nil {
		t.Errorf("deleting a non-admin: %v", err)
	}
	if err := s.DeleteUser(ctx, "no-such-user"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("deleting a missing user: %v, want ErrUserNotFound", err)
	}
}

// Two admins removed at once, by any pair of the three ways: exactly one
// change commits, and an active admin always remains (Strix vuln-0004).
func TestConcurrentAdminRemovalsLeaveAnAdmin(t *testing.T) {
	s := newTestStorage(t)
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	role, err := s.GetRoleByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ways := map[string]func(u *model.User) error{
		"demote": func(u *model.User) error { return s.RemoveRoleFromUser(ctx, u.ID, role.ID) },
		"deactivate": func(u *model.User) error {
			c := *u
			c.IsActive = false
			return s.UpdateUser(ctx, &c)
		},
		"delete": func(u *model.User) error { return s.DeleteUser(ctx, u.ID) },
	}
	round := 0
	var previous []*model.User
	for nameA, wayA := range ways {
		for nameB, wayB := range ways {
			for rep := 0; rep < 5; rep++ {
				round++
				a := newAdmin(t, s, fmt.Sprintf("a%d", round))
				b := newAdmin(t, s, fmt.Sprintf("b%d", round))
				// With a and b in place, last round's survivor can go, so the
				// pair are the only admins.
				for _, u := range previous {
					if err := s.DeleteUser(ctx, u.ID); err != nil && !errors.Is(err, ErrUserNotFound) {
						t.Fatal(err)
					}
				}
				previous = []*model.User{a, b}
				if n := activeAdmins(t, s); n != 2 {
					t.Fatalf("round %d starts with %d active admins, want 2", round, n)
				}

				var wg sync.WaitGroup
				var errA, errB error
				start := make(chan struct{})
				wg.Add(2)
				go func() { defer wg.Done(); <-start; errA = wayA(a) }()
				go func() { defer wg.Done(); <-start; errB = wayB(b) }()
				close(start)
				wg.Wait()

				ok := 0
				for _, err := range []error{errA, errB} {
					switch {
					case err == nil:
						ok++
					case !errors.Is(err, ErrLastAdmin):
						t.Fatalf("%s vs %s: %v", nameA, nameB, err)
					}
				}
				if n := activeAdmins(t, s); ok != 1 || n != 1 {
					t.Fatalf("%s vs %s: %d succeeded, %d active admins left; want 1 and 1", nameA, nameB, ok, n)
				}
			}
		}
	}
}
