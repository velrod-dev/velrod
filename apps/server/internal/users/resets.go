package users

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ResetLifetime is how long a password reset link works, from when it was made: long enough to hand over by hand, as
// Velrod sends no mail.
const ResetLifetime = 24 * time.Hour

// ErrNoReset means no open reset link has the token: it was never made, was used or replaced, or has ended.
var ErrNoReset = errors.New("no open password reset link has this token")

// Reset is an open password reset link, and the account it sets a new password on.
type Reset struct {
	User      User
	ExpiresAt time.Time
}

const resetColumns = `u.id, u.email, u.name, u.role, u.created_at, r.created_at + $1::interval`

func scanReset(row pgx.CollectableRow) (Reset, error) {
	var r Reset
	err := row.Scan(&r.User.ID, &r.User.Email, &r.User.Name, &r.User.Role, &r.User.CreatedAt, &r.ExpiresAt)
	return r, err
}

// ByEmail returns the account with email, whatever its case and the spaces around it, or ErrNoUser.
func (s *Store) ByEmail(ctx context.Context, email string) (User, error) {
	u, _, err := s.byEmail(ctx, strings.TrimSpace(email))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoUser
	}
	return u, err
}

// ChangePassword gives the account whose current password c holds a new one, if c's is still its password, and ends
// every session of theirs but the one whose token is keep, the one they changed it from, and any open reset link. It
// returns ErrWrongCredentials if the password changed since c was checked, as by a reset, which a change must not undo;
// ErrNoUser if the account went; or a *validation.Error naming password.
func (s *Store) ChangePassword(ctx context.Context, c Credential, password, keep string) error {
	hash, err := newPasswordHash(password)
	if err != nil {
		return err
	}
	_, err = changeAccounts(ctx, s, func(tx pgx.Tx) (User, error) {
		if _, err := c.still(ctx, tx); err != nil {
			return User{}, err
		}
		return setPassword(ctx, tx, c.User.ID, hash, keep)
	})
	return err
}

// setPassword stores hash as the password of the account with id, ending its sessions but keep's and its reset link,
// and returns the account, or ErrNoUser. Call it inside changeAccounts.
func setPassword(ctx context.Context, tx pgx.Tx, id uuid.UUID, hash, keep string) (User, error) {
	rows, _ := tx.Query(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1 RETURNING `+userColumns, id, hash)
	u, err := pgx.CollectExactlyOneRow(rows, scanUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoUser
	}
	if err != nil {
		return User{}, err
	}
	var kept []byte
	if keep != "" {
		kept = hashToken(keep)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND token_hash IS DISTINCT FROM $2`, id, kept); err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE user_id = $1`, id); err != nil {
		return User{}, err
	}
	return u, nil
}

// MakeResetLink makes a link that sets a new password on the account with id, replacing any open one, and returns it
// with the token for its link. The database keeps only the token's SHA-256, so the link can't be shown again. It
// returns ErrNoUser.
func (s *Store) MakeResetLink(ctx context.Context, id uuid.UUID) (Reset, string, error) {
	token := newToken()
	r, err := changeAccounts(ctx, s, func(tx pgx.Tx) (Reset, error) {
		if _, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE created_at <= now() - $1::interval`, ResetLifetime); err != nil {
			return Reset{}, err
		}
		rows, _ := tx.Query(ctx, `WITH r AS (
				INSERT INTO password_resets (token_hash, user_id) VALUES ($2, $3)
				ON CONFLICT (user_id) DO UPDATE SET token_hash = excluded.token_hash, created_at = now()
				RETURNING *)
			SELECT `+resetColumns+` FROM r JOIN users u ON u.id = r.user_id`, ResetLifetime, hashToken(token), id)
		r, err := pgx.CollectExactlyOneRow(rows, scanReset)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "password_resets_user_id_fkey" {
			return Reset{}, ErrNoUser
		}
		return r, err
	})
	if err != nil {
		return Reset{}, "", err
	}
	return r, token, nil
}

// OpenReset returns the open reset link with token, or ErrNoReset.
func (s *Store) OpenReset(ctx context.Context, token string) (Reset, error) {
	if len(token) != tokenLength {
		return Reset{}, ErrNoReset
	}
	rows, _ := s.pool.Query(ctx, `SELECT `+resetColumns+` FROM password_resets r JOIN users u ON u.id = r.user_id
		WHERE r.token_hash = $2 AND r.created_at > now() - $1::interval`, ResetLifetime, hashToken(token))
	r, err := pgx.CollectExactlyOneRow(rows, scanReset)
	if errors.Is(err, pgx.ErrNoRows) {
		return Reset{}, ErrNoReset
	}
	return r, err
}

// ResetPassword uses the reset link with token: it sets password on its account, ends every session of theirs and
// ends the link, so it works once, then signs the account in. It returns ErrNoReset before anything else is looked at, then a *validation.Error
// naming password.
func (s *Store) ResetPassword(ctx context.Context, token, password string) (Session, error) {
	if _, err := s.OpenReset(ctx, token); err != nil {
		return Session{}, err
	}
	// Hashed before the transaction, so it holds the lock no longer than the writes take
	hash, err := newPasswordHash(password)
	if err != nil {
		return Session{}, err
	}
	return s.resetPassword(ctx, token, hash)
}

// resetPassword ends the reset link with token, if it's still open, stores hash as its account's password, and signs
// the account in with it.
func (s *Store) resetPassword(ctx context.Context, token, hash string) (Session, error) {
	// Under the lock every change to accounts takes, as removing the account would otherwise deadlock with this
	return changeAccounts(ctx, s, func(tx pgx.Tx) (Session, error) {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `DELETE FROM password_resets WHERE token_hash = $1 AND created_at > now() - $2::interval
			RETURNING user_id`, hashToken(token), ResetLifetime).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, ErrNoReset
		}
		if err != nil {
			return Session{}, err
		}
		u, err := setPassword(ctx, tx, id, hash, "")
		if err != nil {
			return Session{}, err
		}
		return startSession(ctx, tx, u)
	})
}
