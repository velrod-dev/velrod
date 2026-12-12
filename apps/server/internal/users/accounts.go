package users

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

var (
	// ErrNoUser means no one has an account with the ID.
	ErrNoUser = errors.New("no one has an account with this ID")
	// ErrLastAdmin means the change would leave Velrod with no admin, and so no one to invite people or change roles.
	ErrLastAdmin = errors.New("velrod needs at least one admin")
)

// Users returns everyone with an account, by name.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users ORDER BY lower(name), lower(email)`)
	return pgx.CollectRows(rows, scanUser)
}

// ChangeRole gives the user with id role, from their next request on. Stopping being an admin ends the invitations
// they made, since those give a role they no longer could. It returns ErrNoUser, ErrLastAdmin, or a
// *validation.Error for a role that isn't one.
func (s *Store) ChangeRole(ctx context.Context, id uuid.UUID, role Role) (User, error) {
	if !role.valid() {
		var errs validation.Errors
		errs.Add("role", roleProblem)
		return User{}, errs.Err()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUsers(ctx, tx); err != nil {
		return User{}, err
	}
	if role != RoleAdmin {
		if err := keepAnAdmin(ctx, tx, id); err != nil {
			return User{}, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM invites WHERE created_by = $1`, id); err != nil {
			return User{}, err
		}
	}
	rows, _ := tx.Query(ctx, `UPDATE users SET role = $2 WHERE id = $1 RETURNING `+userColumns, id, role)
	u, err := pgx.CollectExactlyOneRow(rows, scanUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoUser
	}
	if err != nil {
		return User{}, err
	}
	return u, tx.Commit(ctx)
}

// Remove deletes the account with id, with its sessions, which signs them out, and the invitations they made. It
// returns ErrNoUser or ErrLastAdmin.
func (s *Store) Remove(ctx context.Context, id uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUsers(ctx, tx); err != nil {
		return err
	}
	if err := keepAnAdmin(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// keepAnAdmin returns ErrLastAdmin if the user with id is the only admin, so they can't stop being one, or ErrNoUser
// if there's no such user. Call it holding lockUsers, so the answer holds until the change commits.
func keepAnAdmin(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var last bool
	err := tx.QueryRow(ctx, `SELECT role = 'admin' AND (SELECT count(*) FROM users WHERE role = 'admin') = 1
		FROM users WHERE id = $1`, id).Scan(&last)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNoUser
	case err != nil:
		return err
	case last:
		return ErrLastAdmin
	}
	return nil
}
