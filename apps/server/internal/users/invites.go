package users

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// InviteLifetime is how long an invitation link works, from when it was made.
const InviteLifetime = 7 * 24 * time.Hour

var (
	// ErrNoInvite means no open invitation has the token or ID: it was never made, was used, replaced or withdrawn,
	// or has ended.
	ErrNoInvite = errors.New("no open invitation has this token or ID")
	// ErrEmailTaken means someone already has an account with the email.
	ErrEmailTaken = errors.New("someone already has an account with this email")
	// ErrNotAdmin means the person inviting stopped being an admin before the invitation was made.
	ErrNotAdmin = errors.New("only an admin can invite people")
)

// Invite is an open invitation: whoever has its link can make an account with its email and role.
type Invite struct {
	ID    uuid.UUID
	Email string
	Role  Role
	// The name of the admin who made it
	InvitedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// NewInvite is an invitation as an admin submits it.
type NewInvite struct {
	Email string
	Role  Role
}

// Joining is what someone accepting an invitation sets for themselves. The invitation gives their email and role.
type Joining struct {
	Name     string
	Password string
}

const inviteColumns = `i.id, i.email, i.role, u.name, i.created_at, i.created_at + $1::interval`

func scanInvite(row pgx.CollectableRow) (Invite, error) {
	var i Invite
	err := row.Scan(&i.ID, &i.Email, &i.Role, &i.InvitedBy, &i.CreatedAt, &i.ExpiresAt)
	return i, err
}

// Invite makes an invitation for n's email from the admin with id by, replacing any open one for the same email, and
// returns it with the token for its link. The database keeps only the token's SHA-256, so the link can't be shown
// again. It returns ErrEmailTaken, ErrNotAdmin, or a *validation.Error.
func (s *Store) Invite(ctx context.Context, by uuid.UUID, n NewInvite) (Invite, string, error) {
	email := strings.TrimSpace(n.Email)
	var errs validation.Errors
	if !validEmail(email) {
		errs.Add("email", emailProblem)
	}
	if !n.Role.valid() {
		errs.Add("role", roleProblem)
	}
	if err := errs.Err(); err != nil {
		return Invite{}, "", err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Invite{}, "", err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	// So by stays an admin, and the email free, until the invitation is in
	if err := lockUsers(ctx, tx); err != nil {
		return Invite{}, "", err
	}
	var admin, taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND role = 'admin'),
		EXISTS (SELECT 1 FROM users WHERE lower(email) = lower($2))`, by, email).Scan(&admin, &taken); err != nil {
		return Invite{}, "", err
	}
	if !admin {
		return Invite{}, "", ErrNotAdmin
	}
	if taken {
		return Invite{}, "", ErrEmailTaken
	}
	if _, err := tx.Exec(ctx, `DELETE FROM invites WHERE created_at <= now() - $1::interval`, InviteLifetime); err != nil {
		return Invite{}, "", err
	}
	token := newToken()
	rows, _ := tx.Query(ctx, `WITH i AS (
			INSERT INTO invites (token_hash, email, role, created_by) VALUES ($2, $3, $4, $5)
			ON CONFLICT ((lower(email))) DO UPDATE SET token_hash = excluded.token_hash, email = excluded.email,
				role = excluded.role, created_by = excluded.created_by, created_at = now()
			RETURNING *)
		SELECT `+inviteColumns+` FROM i JOIN users u ON u.id = i.created_by`,
		InviteLifetime, hashToken(token), email, n.Role, by)
	invite, err := pgx.CollectExactlyOneRow(rows, scanInvite)
	if err != nil {
		return Invite{}, "", err
	}
	return invite, token, tx.Commit(ctx)
}

// Invites returns the open invitations, newest first.
func (s *Store) Invites(ctx context.Context) ([]Invite, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+inviteColumns+` FROM invites i JOIN users u ON u.id = i.created_by
		WHERE i.created_at > now() - $1::interval ORDER BY i.created_at DESC`, InviteLifetime)
	return pgx.CollectRows(rows, scanInvite)
}

// Withdraw ends the invitation with id, so its link stops working. It returns ErrNoInvite if there's no such open
// invitation.
func (s *Store) Withdraw(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM invites WHERE id = $1 AND created_at > now() - $2::interval`, id, InviteLifetime)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNoInvite
	}
	return nil
}

// OpenInvite returns the open invitation whose link has token, or ErrNoInvite.
func (s *Store) OpenInvite(ctx context.Context, token string) (Invite, error) {
	if len(token) != tokenLength {
		return Invite{}, ErrNoInvite
	}
	rows, _ := s.pool.Query(ctx, `SELECT `+inviteColumns+` FROM invites i JOIN users u ON u.id = i.created_by
		WHERE i.token_hash = $2 AND i.created_at > now() - $1::interval`, InviteLifetime, hashToken(token))
	invite, err := pgx.CollectExactlyOneRow(rows, scanInvite)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invite{}, ErrNoInvite
	}
	return invite, err
}

// Join accepts the invitation whose link has token: it makes an account with the invitation's email and role and j's
// name and password, and ends the invitation, so its link works once. It returns ErrNoInvite before anything else is
// looked at, then a *validation.Error. No one else can have the email: Invite checked, and holds lockUsers as this
// does.
func (s *Store) Join(ctx context.Context, token string, j Joining) (User, error) {
	invite, err := s.OpenInvite(ctx, token)
	if err != nil {
		return User{}, err
	}
	// Hashed before the transaction, so it holds the lock no longer than the writes take
	v, err := New{Email: invite.Email, Name: j.Name, Password: j.Password}.normalize()
	if err != nil {
		return User{}, err
	}
	return s.join(ctx, token, v)
}

// join ends the invitation with token, if it's still open, and makes v's account with its email and role.
func (s *Store) join(ctx context.Context, token string, v valid) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	// First, as every change to accounts takes it: a demotion ending this invitation would otherwise deadlock with it
	if err := lockUsers(ctx, tx); err != nil {
		return User{}, err
	}
	var email string
	var role Role
	err = tx.QueryRow(ctx, `DELETE FROM invites WHERE token_hash = $1 AND created_at > now() - $2::interval
		RETURNING email, role`, hashToken(token), InviteLifetime).Scan(&email, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoInvite
	}
	if err != nil {
		return User{}, err
	}
	rows, _ := tx.Query(ctx, `INSERT INTO users (email, name, password_hash, role) VALUES ($1, $2, $3, $4)
		RETURNING `+userColumns, email, v.name, v.passwordHash, role)
	u, err := pgx.CollectExactlyOneRow(rows, scanUser)
	if err != nil {
		return User{}, err
	}
	return u, tx.Commit(ctx)
}
