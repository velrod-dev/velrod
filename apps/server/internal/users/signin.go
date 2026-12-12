package users

import (
	"context"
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
	// The throttle forgets windows that have closed once it holds this many emails
	pruneAt = 1024
)

// SignIn checks people's email and password, throttling each email's attempts. It's safe for concurrent use.
type SignIn struct {
	store    *Store
	mu       sync.Mutex
	attempts map[string]*window
	// dummy is the hash an email without an account is checked against, so it takes as long to refuse as a wrong
	// password does
	dummy func() string
}

// window is an email's attempts since its first in the window.
type window struct {
	opened time.Time
	count  int
}

// NewSignIn returns a SignIn for the accounts in store.
func NewSignIn(store *Store) *SignIn {
	return &SignIn{store: store, attempts: make(map[string]*window), dummy: sync.OnceValue(func() string {
		h, err := passwords.Hash(newToken())
		if err != nil {
			panic(err)
		}
		return h
	})}
}

// Check returns the account with email and password. A wrong email or password returns ErrWrongCredentials, and too
// many attempts with the email a *ThrottledError, whether it has an account or not.
func (s *SignIn) Check(ctx context.Context, email, password string) (User, error) {
	key := strings.ToLower(strings.TrimSpace(email))
	if wait := s.attempt(key, time.Now()); wait > 0 {
		return User{}, &ThrottledError{RetryAfter: wait}
	}
	u, hash, err := s.store.byEmail(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		_, _ = passwords.Match(password, s.dummy())
		return User{}, ErrWrongCredentials
	}
	if err != nil {
		return User{}, err
	}
	ok, err := passwords.Match(password, hash)
	if err != nil {
		return User{}, err
	}
	if !ok {
		return User{}, ErrWrongCredentials
	}
	s.mu.Lock()
	delete(s.attempts, key)
	s.mu.Unlock()
	return u, nil
}

// attempt counts an attempt with the email key at now, before its password is checked, so attempts made at once can't
// get past the limit together. It returns how long until the email may try again, or 0 if it may now.
func (s *SignIn) attempt(key string, now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.attempts[key]
	if w == nil || now.Sub(w.opened) >= attemptWindow {
		if len(s.attempts) >= pruneAt {
			s.prune(now)
		}
		w = &window{opened: now}
		s.attempts[key] = w
	}
	if w.count >= maxAttempts {
		return w.opened.Add(attemptWindow).Sub(now)
	}
	w.count++
	return 0
}

func (s *SignIn) prune(now time.Time) {
	for key, w := range s.attempts {
		if now.Sub(w.opened) >= attemptWindow {
			delete(s.attempts, key)
		}
	}
}

// byEmail returns the account with email, whatever its case, and its password hash.
func (s *Store) byEmail(ctx context.Context, email string) (User, string, error) {
	var u User
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT `+userColumns+`, password_hash FROM users WHERE lower(email) = lower($1)`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt, &hash)
	return u, hash, err
}
