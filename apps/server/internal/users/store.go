package users

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrWrongSetupCode means the setup code isn't the one the API printed when it started.
	ErrWrongSetupCode = errors.New("the setup code is wrong")
	// ErrHasUsers means someone has an account already, so there's no first admin to create.
	ErrHasUsers = errors.New("velrod already has an admin")
)

// Store keeps accounts in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

const userColumns = `id, email, name, role, created_at`

func scanUser(row pgx.CollectableRow) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt)
	return u, err
}

// hasUsers reports whether anyone has an account.
func (s *Store) hasUsers(ctx context.Context) (bool, error) {
	var has bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&has)
	return has, err
}

// createFirstAdmin checks n and stores it as an admin, if no one has an account yet.
func (s *Store) createFirstAdmin(ctx context.Context, n New) (User, error) {
	v, err := n.normalize()
	if err != nil {
		return User{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	// So two can't both be first
	if err := lockUsers(ctx, tx); err != nil {
		return User{}, err
	}
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&has); err != nil {
		return User{}, err
	}
	if has {
		return User{}, ErrHasUsers
	}
	rows, _ := tx.Query(ctx, `INSERT INTO users (email, name, password_hash, role) VALUES ($1, $2, $3, $4)
		RETURNING `+userColumns, v.email, v.name, v.passwordHash, RoleAdmin)
	u, err := pgx.CollectExactlyOneRow(rows, scanUser)
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return u, nil
}

// lockUsers holds back every other change to accounts, to who has one, their roles and their passwords, until tx
// ends, so what tx checks stays true until it commits: that no one has an account, or that another admin remains.
// Every such change takes it first, so none waits on another in a cycle. Sign-ins and sessions only read accounts,
// and carry on.
func lockUsers(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

// FirstAdmin lets whoever has the setup code create the first account, an admin, while no one has one. The code is
// new each time the API starts, and only the API's log shows it, so having it shows access to the server Velrod runs
// on.
type FirstAdmin struct {
	store *Store
	code  string
}

// NewFirstAdmin returns a FirstAdmin with a new setup code, of 128 random bits.
func NewFirstAdmin(store *Store) *FirstAdmin {
	return &FirstAdmin{store: store, code: rand.Text()}
}

// Code is the setup code, for the API to print in its log.
func (f *FirstAdmin) Code() string {
	return f.code
}

// Needed reports whether no one has an account yet, so the first admin can be created.
func (f *FirstAdmin) Needed(ctx context.Context) (bool, error) {
	has, err := f.store.hasUsers(ctx)
	return !has, err
}

// Create checks code, whatever its case and the spaces around it, then n, and stores n as the first admin. A wrong
// code returns ErrWrongSetupCode before anything else is looked at; ErrHasUsers means someone has an account already.
// Invalid input returns a *validation.Error.
func (f *FirstAdmin) Create(ctx context.Context, code string, n New) (User, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if subtle.ConstantTimeCompare([]byte(code), []byte(f.code)) != 1 {
		return User{}, ErrWrongSetupCode
	}
	return f.store.createFirstAdmin(ctx, n)
}
