package users

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
)

// ErrWrongCredentials means no account has the email and password. It doesn't say which is wrong, so sign-in tells no
// one whether an account exists.
var ErrWrongCredentials = errors.New("the email or password is wrong")

// ThrottledError means an email had too many sign-in attempts lately, so its next waits RetryAfter.
type ThrottledError struct {
	RetryAfter time.Duration
}

func (e *ThrottledError) Error() string {
	return fmt.Sprintf("too many sign-in attempts with this email: try again in %v", e.RetryAfter.Round(time.Second))
}

// Each email gets this many attempts in a window, which its first attempt opens (OWASP's Authentication Cheat Sheet
// ties the count to the account, checked 2026-12-12)
const (
	maxAttempts   = 5
	attemptWindow = 15 * time.Minute
	// The throttle follows at most this many emails at once. Past it, the window opened longest ago goes: refusing new
	// emails instead would let anyone shut everyone out by trying many addresses.
	maxEmails = 50_000
)

// SignIn checks people's email and password, throttling each email's attempts. It's safe for concurrent use.
type SignIn struct {
	store *Store
	mu    sync.Mutex
	// Each email's open window, by the email's SHA-256, so a long one costs no more to keep than a short one
	attempts map[[sha256.Size]byte]*window
	// The same windows, oldest first, so closed ones go from the front without a look at the rest
	opened []*window
	// dummy is the hash an email without an account is checked against, so it takes as long to refuse as a wrong
	// password does
	dummy func() string
}

// window is an email's attempts since its first in the window.
type window struct {
	key    [sha256.Size]byte
	opened time.Time
	count  int
}

// NewSignIn returns a SignIn for the accounts in store.
func NewSignIn(store *Store) *SignIn {
	return &SignIn{store: store, attempts: make(map[[sha256.Size]byte]*window), dummy: sync.OnceValue(func() string {
		h, err := passwords.Hash(newToken())
		if err != nil {
			panic(err)
		}
		return h
	})}
}

// Credential is an account whose password someone just showed, with the hash it matched. A session starts from one, and
// a password changes with one, only while the account's password is still that hash.
type Credential struct {
	User User
	hash string
}

// still returns c's account as it is now, inside changeAccounts, so it stays so until the change commits. It returns
// ErrWrongCredentials if the account's password changed since c was checked, or ErrNoUser if the account went.
func (c Credential) still(ctx context.Context, tx pgx.Tx) (User, error) {
	var u User
	var hash string
	err := tx.QueryRow(ctx, `SELECT `+userColumns+`, password_hash FROM users WHERE id = $1`, c.User.ID).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoUser
	}
	if err == nil && hash != c.hash {
		return User{}, ErrWrongCredentials
	}
	return u, err
}

// Check returns the credential of the account with email and password. A wrong email or password returns
// ErrWrongCredentials, and too many attempts with the email a *ThrottledError, whether it has an account or not.
func (s *SignIn) Check(ctx context.Context, email, password string) (Credential, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	key := sha256.Sum256([]byte(email))
	if wait := s.attempt(key, time.Now()); wait > 0 {
		return Credential{}, &ThrottledError{RetryAfter: wait}
	}
	u, hash, err := s.store.byEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		_, _ = passwords.Match(password, s.dummy())
		return Credential{}, ErrWrongCredentials
	}
	if err != nil {
		return Credential{}, err
	}
	ok, err := passwords.Match(password, hash)
	if err != nil {
		return Credential{}, err
	}
	if !ok {
		return Credential{}, ErrWrongCredentials
	}
	// The right password starts the count again
	s.mu.Lock()
	if w := s.attempts[key]; w != nil {
		w.count = 0
	}
	s.mu.Unlock()
	return Credential{User: u, hash: hash}, nil
}

// attempt counts an attempt with the email key at now, before its password is checked, so attempts made at once can't
// get past the limit together. It returns how long until the email may try again, or 0 if it may now.
func (s *SignIn) attempt(key [sha256.Size]byte, now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Closed windows are the oldest, so each goes once, from the front
	for len(s.opened) > 0 && now.Sub(s.opened[0].opened) >= attemptWindow {
		s.dropOldest()
	}
	w := s.attempts[key]
	if w == nil {
		if len(s.opened) >= maxEmails {
			s.dropOldest()
		}
		w = &window{key: key, opened: now}
		s.attempts[key] = w
		s.opened = append(s.opened, w)
	}
	if w.count >= maxAttempts {
		return w.opened.Add(attemptWindow).Sub(now)
	}
	w.count++
	return 0
}

// dropOldest forgets the window opened longest ago.
func (s *SignIn) dropOldest() {
	delete(s.attempts, s.opened[0].key)
	s.opened[0] = nil
	s.opened = s.opened[1:]
}

// byEmail returns the account with email, whatever its case, and its password hash.
func (s *Store) byEmail(ctx context.Context, email string) (User, string, error) {
	var u User
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT `+userColumns+`, password_hash FROM users WHERE lower(email) = lower($1)`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt, &hash)
	return u, hash, err
}
