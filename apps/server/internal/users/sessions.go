package users

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// IdleTimeout ends a session no request has used for this long.
	IdleTimeout = time.Hour
	// SessionLifetime ends a session this long after sign-in, however much it's used.
	SessionLifetime = 12 * time.Hour
	// A session's last use is recorded at most this often, so requests don't each write
	touchInterval = time.Minute
	// 32 random bytes in unpadded base64url
	tokenLength = 43
)

// ErrNoSession means no session has the token, or it has ended.
var ErrNoSession = errors.New("no session has this token, or it has ended")

// Session is a session just started: whose it is, and the token for the browser's cookie. The database keeps only the
// token's SHA-256.
type Session struct {
	User  User
	Token string
}

// StartSession signs in the account whose password c holds, if that's still its password: otherwise a reset or a change
// between the check and now would leave the old password signing people in. A changed password, or an account gone,
// returns ErrWrongCredentials.
func (s *Store) StartSession(ctx context.Context, c Credential) (Session, error) {
	return changeAccounts(ctx, s, func(tx pgx.Tx) (Session, error) {
		u, err := c.still(ctx, tx)
		if errors.Is(err, ErrNoUser) {
			return Session{}, ErrWrongCredentials
		}
		if err != nil {
			return Session{}, err
		}
		return startSession(ctx, tx, u)
	})
}

// startSession signs u in, inside changeAccounts, so no change to their password can come between: StartSession's
// check, or the change that set it. Sessions that have ended go at the same time.
func startSession(ctx context.Context, tx pgx.Tx, u User) (Session, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE created_at <= now() - $1::interval OR last_used_at <= now() - $2::interval`,
		SessionLifetime, IdleTimeout); err != nil {
		return Session{}, err
	}
	token := newToken()
	if _, err := tx.Exec(ctx, `INSERT INTO sessions (token_hash, user_id) VALUES ($1, $2)`, hashToken(token), u.ID); err != nil {
		return Session{}, err
	}
	return Session{User: u, Token: token}, nil
}

// SessionUser returns who the session with token is for, and records that it was used, which keeps it from going idle.
// It returns ErrNoSession if there's no such session, or it has ended.
func (s *Store) SessionUser(ctx context.Context, token string) (User, error) {
	if len(token) != tokenLength {
		return User{}, ErrNoSession
	}
	hash := hashToken(token)
	var u User
	var stale bool
	// Times are the database's, as the session's are
	err := s.pool.QueryRow(ctx, `SELECT u.id, u.email, u.name, u.role, u.created_at, s.last_used_at <= now() - $4::interval
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.created_at > now() - $2::interval AND s.last_used_at > now() - $3::interval`,
		hash, SessionLifetime, IdleTimeout, touchInterval).Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoSession
	}
	if err != nil {
		return User{}, err
	}
	if stale {
		if _, err := s.pool.Exec(ctx, `UPDATE sessions SET last_used_at = now() WHERE token_hash = $1`, hash); err != nil {
			return User{}, err
		}
	}
	return u, nil
}

// EndSession signs the session with token out. A token with no session is already signed out.
func (s *Store) EndSession(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hashToken(token))
	return err
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// newToken returns 256 random bits in unpadded base64url, which a cookie carries as it is.
func newToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
