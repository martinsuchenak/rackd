package storage

import (
	"context"
	"errors"
	"fmt"
)

// ErrLastAdmin is returned when a change would leave no active admin.
var ErrLastAdmin = errors.New("this would leave no active admin")

// keepingAnAdmin runs change in a transaction and commits it only if it
// leaves an active admin, when there was one before. Every change that could
// remove an admin (deactivating, deleting, or taking the admin role from a
// user) goes through here, so the check and the change are one step: two
// admins demoting each other at once can't both see the other still there.
//
// The transaction first writes the admin role's row, which each backend locks
// until commit (SQLite's BEGIN IMMEDIATE already serializes writers; on
// PostgreSQL and MySQL it is the row lock), so these changes run one at a time
// and each counts admins after the last one committed.
func (s *SQLiteStorage) keepingAnAdmin(ctx context.Context, change func(tx dbConn) error) error {
	tx, err := s.q.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE roles SET name = name WHERE name = 'admin'`); err != nil {
		return fmt.Errorf("locking the admin role: %w", err)
	}
	before, err := countActiveAdmins(ctx, tx)
	if err != nil {
		return err
	}
	if err := change(tx); err != nil {
		return err
	}
	if before > 0 {
		after, err := countActiveAdmins(ctx, tx)
		if err != nil {
			return err
		}
		if after == 0 {
			return ErrLastAdmin
		}
	}
	return tx.Commit()
}

// countActiveAdmins counts active users holding the admin role.
func countActiveAdmins(ctx context.Context, tx dbConn) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users u
		WHERE u.is_active = ? AND EXISTS (
			SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = u.id AND r.name = 'admin')`, true).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting active admins: %w", err)
	}
	return n, nil
}
