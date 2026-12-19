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

// createFirstAdmin checks n and stores it as an admin, if no one has an account yet, and signs them in.
func (s *Store) createFirstAdmin(ctx context.Context, n New) (Session, error) {
	v, err := n.normalize()
	if err != nil {
		return Session{}, err
	}
	// The lock keeps two from both being first
	return changeAccounts(ctx, s, func(tx pgx.Tx) (Session, error) {
		var has bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&has); err != nil {
			return Session{}, err
		}
		if has {
			return Session{}, ErrHasUsers
		}
		rows, _ := tx.Query(ctx, `INSERT INTO users (email, name, password_hash, role) VALUES ($1, $2, $3, $4)
			RETURNING `+userColumns, v.email, v.name, v.passwordHash, RoleAdmin)
		u, err := pgx.CollectExactlyOneRow(rows, scanUser)
		if err != nil {
			return Session{}, err
		}
		return startSession(ctx, tx, u)
	})
}

// changeAccounts runs change in a transaction that first locks the users table, and commits what it did unless it
// failed. Every change to accounts, to who has one, their roles and their passwords, goes through here, and so does
// every session that starts, so what change checks stays true until it commits, such as that no one has an account,
// that another admin remains or that a password is still the one shown, and no two changes wait on each other in a
// cycle. Reading a session's account only reads, and carries on.
func changeAccounts[T any](ctx context.Context, s *Store, change func(tx pgx.Tx) (T, error)) (T, error) {
	var out T
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var err error
		out, err = change(tx)
		return err
	})
	if err != nil {
		var none T
		return none, err
	}
	return out, nil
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

// Check says whether code is the setup code while no one has an account, as Create would: ErrWrongSetupCode before
// anything else is looked at, then ErrHasUsers if someone has one.
func (f *FirstAdmin) Check(ctx context.Context, code string) error {
	if !f.matches(code) {
		return ErrWrongSetupCode
	}
	has, err := f.store.hasUsers(ctx)
	if err == nil && has {
		err = ErrHasUsers
	}
	return err
}

// Create checks code, then n, stores n as the first admin and signs them in. A wrong code returns ErrWrongSetupCode
// before anything else is looked at; ErrHasUsers means someone has an account already. Invalid input returns a
// *validation.Error.
func (f *FirstAdmin) Create(ctx context.Context, code string, n New) (Session, error) {
	if !f.matches(code) {
		return Session{}, ErrWrongSetupCode
	}
	return f.store.createFirstAdmin(ctx, n)
}

// matches reports whether code is the setup code, whatever its case and the spaces around it, in constant time.
func (f *FirstAdmin) matches(code string) bool {
	code = strings.ToUpper(strings.TrimSpace(code))
	return subtle.ConstantTimeCompare([]byte(code), []byte(f.code)) == 1
}
