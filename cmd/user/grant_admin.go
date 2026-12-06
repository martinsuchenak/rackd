package user

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/paularlott/cli"

	"github.com/martinsuchenak/rackd/cmd/internal/flags"
	"github.com/martinsuchenak/rackd/internal/log"
	"github.com/martinsuchenak/rackd/internal/storage"
	"github.com/martinsuchenak/rackd/pkg/model"
)

// GrantAdminCommand returns a command that gives a user the admin role
// directly in the database, without a running server or an authenticated
// API token. It is the recovery path when no one can administer rackd: the
// server refuses to remove the last active admin, but an install can still
// lose its admins outside the app (a restored backup, a hand-edited
// database). The server should be stopped while this runs.
func GrantAdminCommand() *cli.Command {
	return &cli.Command{
		Name:  "grant-admin",
		Usage: "Give a user the admin role directly in the database, reactivating them if needed (no server required)",
		Flags: []cli.Flag{
			flags.DataDir(),
			&cli.StringFlag{Name: "username", Usage: "Username of the account to make an admin", Required: true},
		},
		Run: func(ctx context.Context, cmd *cli.Command) error {
			dataDir := flags.ResolveDataDir(cmd)
			username := cmd.GetString("username")

			log.Init("console", "error", os.Stderr)
			store, err := storage.NewExtendedStorageWithOptions(dataDir, flags.StorageOptions())
			if err != nil {
				return fmt.Errorf("failed to open database in %s: %w", dataDir, err)
			}
			defer func() { _ = store.Close() }()

			res, err := grantAdmin(ctx, store, username)
			if err != nil {
				return err
			}
			switch {
			case !res.roleAdded && !res.reactivated:
				fmt.Printf("%q is already an active admin; nothing changed.\n", username)
				return nil
			case res.roleAdded && res.reactivated:
				fmt.Printf("%q was reactivated and given the admin role.\n", username)
			case res.reactivated:
				fmt.Printf("%q already had the admin role and was reactivated.\n", username)
			default:
				fmt.Printf("%q was given the admin role.\n", username)
			}
			fmt.Println("The change is recorded in the audit log with source \"cli\".")
			fmt.Println("Sign in again as this user to use the admin role.")
			return nil
		},
	}
}

// adminGranter is the storage grantAdmin needs.
type adminGranter interface {
	GetUserByUsername(ctx context.Context, username string) (*model.User, error)
	GetRoleByName(ctx context.Context, name string) (*model.Role, error)
	GetUserRoles(ctx context.Context, userID string) ([]model.Role, error)
	UpdateUser(ctx context.Context, user *model.User) error
	AssignRoleToUser(ctx context.Context, userID, roleID string) error
	CreateAuditLog(ctx context.Context, log *model.AuditLog) error
}

type grantResult struct {
	roleAdded   bool
	reactivated bool
}

// grantAdmin makes username an active admin and records what it changed in
// the audit log. Running it again changes nothing.
func grantAdmin(ctx context.Context, store adminGranter, username string) (grantResult, error) {
	var res grantResult
	user, err := store.GetUserByUsername(ctx, username)
	if err != nil {
		return res, fmt.Errorf("user %q not found: %w", username, err)
	}
	admin, err := store.GetRoleByName(ctx, "admin")
	if err != nil {
		return res, fmt.Errorf("the built-in admin role is missing: %w", err)
	}
	roles, err := store.GetUserRoles(ctx, user.ID)
	if err != nil {
		return res, fmt.Errorf("failed to read %q's roles: %w", username, err)
	}
	res.roleAdded = true
	for _, r := range roles {
		if r.ID == admin.ID {
			res.roleAdded = false
		}
	}

	if !user.IsActive {
		user.IsActive = true
		if err := store.UpdateUser(ctx, user); err != nil {
			return res, fmt.Errorf("failed to reactivate %q: %w", username, err)
		}
		res.reactivated = true
	}
	if res.roleAdded {
		if err := store.AssignRoleToUser(ctx, user.ID, admin.ID); err != nil {
			return res, fmt.Errorf("failed to give %q the admin role: %w", username, err)
		}
	}
	if !res.roleAdded && !res.reactivated {
		return res, nil
	}

	changes, _ := json.Marshal(map[string]bool{"admin_role_added": res.roleAdded, "reactivated": res.reactivated})
	entry := &model.AuditLog{
		Action: "grant-admin", Resource: "user", ResourceID: user.ID,
		Username: "offline (rackd user grant-admin)", Changes: string(changes),
		Status: "success", Source: "cli",
	}
	if err := store.CreateAuditLog(ctx, entry); err != nil {
		return res, fmt.Errorf("%q is now an admin, but the audit entry couldn't be written: %w", username, err)
	}
	return res, nil
}
