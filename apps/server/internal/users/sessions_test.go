package users

import (
	"errors"
	"testing"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
)

// credentialOf is u's credential for their password as it is now, as a sign-in that just checked it holds.
func credentialOf(t *testing.T, store *Store, u User) Credential {
	t.Helper()
	var hash string
	if err := store.pool.QueryRow(t.Context(), `SELECT password_hash FROM users WHERE id = $1`, u.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return Credential{User: u, hash: hash}
}

// sessionOf signs u in, returning the session's token.
func sessionOf(t *testing.T, store *Store, u User) string {
	t.Helper()
	s, err := store.StartSession(t.Context(), credentialOf(t, store, u))
	if err != nil {
		t.Fatal(err)
	}
	return s.Token
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSessions(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()

	token := sessionOf(t, store, ada)
	if len(token) != tokenLength {
		t.Fatalf("token %q has %d characters, want %d", token, len(token), tokenLength)
	}
	if u, err := store.SessionUser(ctx, token); err != nil || u.ID != ada.ID || u.Role != RoleAdmin {
		t.Fatalf("SessionUser = %+v, %v, want Ada", u, err)
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM sessions`).Scan(&stored); err != nil || string(stored) == token {
		t.Fatalf("stored %q (err %v), want the token's hash", stored, err)
	}

	other := sessionOf(t, store, ada)
	if other == token {
		t.Fatalf("a second session has token %q, want a new one", other)
	}
	last := "A"
	if token[tokenLength-1] == 'A' {
		last = "B"
	}
	for _, bad := range []string{"", "short", token[:tokenLength-1] + last, newToken()} {
		if _, err := store.SessionUser(ctx, bad); !errors.Is(err, ErrNoSession) {
			t.Errorf("SessionUser(%q) = %v, want ErrNoSession", bad, err)
		}
	}

	if err := store.EndSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SessionUser(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("SessionUser after signing out = %v, want ErrNoSession", err)
	}
	// Signing one session out leaves the other
	if _, err := store.SessionUser(ctx, other); err != nil {
		t.Fatalf("the other session: %v", err)
	}
}

func TestSessionsEnd(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()
	// age sets a session's times back, as if it started and was last used that long ago
	age := func(token string, started, used time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE sessions SET created_at = now() - $2::interval, last_used_at = now() - $3::interval WHERE token_hash = $1`,
			hashToken(token), started, used); err != nil {
			t.Fatal(err)
		}
	}
	lastUsed := func(token string) time.Duration {
		t.Helper()
		var ago time.Duration
		if err := pool.QueryRow(ctx, `SELECT now() - last_used_at FROM sessions WHERE token_hash = $1`, hashToken(token)).Scan(&ago); err != nil {
			t.Fatal(err)
		}
		return ago
	}

	for _, c := range []struct {
		name          string
		started, used time.Duration
		ended         bool
	}{
		{"used lately", time.Hour, 30 * time.Second, false},
		{"idle nearly an hour", 2 * time.Hour, IdleTimeout - time.Minute, false},
		{"idle an hour", 2 * time.Hour, IdleTimeout + time.Second, true},
		{"in use at the end of its lifetime", SessionLifetime + time.Second, time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			token := sessionOf(t, store, ada)
			age(token, c.started, c.used)
			if _, err := store.SessionUser(ctx, token); errors.Is(err, ErrNoSession) != c.ended {
				t.Fatalf("SessionUser = %v, want ended %v", err, c.ended)
			}
		})
	}

	t.Run("its use is recorded at most once a minute", func(t *testing.T) {
		token := sessionOf(t, store, ada)
		age(token, time.Hour, 30*time.Second)
		if _, err := store.SessionUser(ctx, token); err != nil {
			t.Fatal(err)
		}
		if ago := lastUsed(token); ago < 30*time.Second {
			t.Fatalf("last used %v ago, want it left at 30s", ago)
		}
		age(token, time.Hour, 2*time.Minute)
		if _, err := store.SessionUser(ctx, token); err != nil {
			t.Fatal(err)
		}
		if ago := lastUsed(token); ago > 5*time.Second {
			t.Fatalf("last used %v ago, want now", ago)
		}
	})

	t.Run("starting one removes those that ended", func(t *testing.T) {
		ended := sessionOf(t, store, ada)
		age(ended, 2*time.Hour, IdleTimeout+time.Second)
		sessionOf(t, store, ada)
		var left int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE token_hash = $1`, hashToken(ended)).Scan(&left); err != nil || left != 0 {
			t.Fatalf("%d ended sessions left (err %v), want 0", left, err)
		}
	})

	t.Run("removing the account ends its sessions", func(t *testing.T) {
		token := sessionOf(t, store, ada)
		if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, ada.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SessionUser(ctx, token); !errors.Is(err, ErrNoSession) {
			t.Fatalf("SessionUser = %v, want ErrNoSession", err)
		}
	})
}
