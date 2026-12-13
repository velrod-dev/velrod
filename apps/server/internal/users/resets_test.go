package users

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

const newPassword = "a different horse battery staple"

// passwordIs reports whether the account with id has password.
func passwordIs(t *testing.T, store *Store, id uuid.UUID, password string) bool {
	t.Helper()
	var hash string
	if err := store.pool.QueryRow(t.Context(), `SELECT password_hash FROM users WHERE id = $1`, id).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	ok, err := passwords.Match(password, hash)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSetPassword(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()

	if err := store.SetPassword(ctx, ada.ID, "short", ""); !isInvalid(err, "password") {
		t.Fatalf("SetPassword with a short password = %v, want it invalid", err)
	}
	if err := store.SetPassword(ctx, uuid.New(), newPassword, ""); !errors.Is(err, ErrNoUser) {
		t.Fatalf("SetPassword of no one = %v, want ErrNoUser", err)
	}

	here, err := store.StartSession(ctx, ada.ID)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere, err := store.StartSession(ctx, ada.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, link, err := store.MakeResetLink(ctx, ada.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.SetPassword(ctx, ada.ID, newPassword, here); err != nil {
		t.Fatal(err)
	}
	if !passwordIs(t, store, ada.ID, newPassword) || passwordIs(t, store, ada.ID, password) {
		t.Fatal("the new password doesn't match, or the old one still does")
	}
	// The session it was changed from stays; every other one, and the reset link, end
	if _, err := store.SessionUser(ctx, here); err != nil {
		t.Fatalf("the session it was changed from: %v", err)
	}
	if _, err := store.SessionUser(ctx, elsewhere); !errors.Is(err, ErrNoSession) {
		t.Fatalf("another session = %v, want ErrNoSession", err)
	}
	if _, err := store.OpenReset(ctx, link); !errors.Is(err, ErrNoReset) {
		t.Fatalf("the reset link = %v, want ErrNoReset", err)
	}
}

func TestResetLinks(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	bo := joined(t, store, ada.ID, "bo@example.com", RoleViewer)
	ctx := t.Context()

	if _, _, err := store.MakeResetLink(ctx, uuid.New()); !errors.Is(err, ErrNoUser) {
		t.Fatalf("MakeResetLink for no one = %v, want ErrNoUser", err)
	}
	reset, token, err := store.MakeResetLink(ctx, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reset.User.ID != bo.ID || reset.User.Email != "bo@example.com" || len(token) != tokenLength ||
		time.Until(reset.ExpiresAt) < ResetLifetime-time.Minute || time.Until(reset.ExpiresAt) > ResetLifetime {
		t.Fatalf("MakeResetLink = %+v and a token of %d characters", reset, len(token))
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM password_resets`).Scan(&stored); err != nil || string(stored) == token {
		t.Fatalf("stored %q (err %v), want the token's hash", stored, err)
	}
	if open, err := store.OpenReset(ctx, token); err != nil || open.User.ID != bo.ID {
		t.Fatalf("OpenReset = %+v, %v", open, err)
	}
	for _, bad := range []string{"", "short", newToken()} {
		if _, err := store.OpenReset(ctx, bad); !errors.Is(err, ErrNoReset) {
			t.Errorf("OpenReset(%q) = %v, want ErrNoReset", bad, err)
		}
	}

	// Making another replaces it
	_, newer, err := store.MakeResetLink(ctx, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenReset(ctx, token); !errors.Is(err, ErrNoReset) {
		t.Fatalf("the replaced link = %v, want ErrNoReset", err)
	}

	session, err := store.StartSession(ctx, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The link is checked before anything else, and a mistake leaves it open
	if _, err := store.ResetPassword(ctx, newToken(), "short"); !errors.Is(err, ErrNoReset) {
		t.Fatalf("ResetPassword with a wrong link = %v, want ErrNoReset", err)
	}
	if _, err := store.ResetPassword(ctx, newer, "short"); !isInvalid(err, "password") {
		t.Fatalf("ResetPassword with a short password = %v, want it invalid", err)
	}
	if _, err := store.OpenReset(ctx, newer); err != nil {
		t.Fatal(err)
	}

	u, err := store.ResetPassword(ctx, newer, newPassword)
	if err != nil || u.ID != bo.ID {
		t.Fatalf("ResetPassword = %+v, %v", u, err)
	}
	if !passwordIs(t, store, bo.ID, newPassword) {
		t.Fatal("the new password doesn't match")
	}
	if _, err := store.SessionUser(ctx, session); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Bo's session after the reset = %v, want ErrNoSession", err)
	}
	if _, err := store.ResetPassword(ctx, newer, newPassword); !errors.Is(err, ErrNoReset) {
		t.Fatalf("ResetPassword with a used link = %v, want ErrNoReset", err)
	}

	// Removing the account takes its link with it
	_, link, err := store.MakeResetLink(ctx, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Remove(ctx, bo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenReset(ctx, link); !errors.Is(err, ErrNoReset) {
		t.Fatalf("the link of a removed account = %v, want ErrNoReset", err)
	}
}

func TestResetLinksEnd(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	bo := joined(t, store, ada.ID, "bo@example.com", RoleViewer)
	ctx := t.Context()
	link := func(id uuid.UUID, age time.Duration) string {
		t.Helper()
		_, token, err := store.MakeResetLink(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE password_resets SET created_at = now() - $2::interval WHERE user_id = $1`, id, age); err != nil {
			t.Fatal(err)
		}
		return token
	}

	current := link(ada.ID, ResetLifetime-time.Minute)
	ended := link(bo.ID, ResetLifetime+time.Second)
	if _, err := store.OpenReset(ctx, current); err != nil {
		t.Fatalf("a link a minute from its end: %v", err)
	}
	if _, err := store.OpenReset(ctx, ended); !errors.Is(err, ErrNoReset) {
		t.Fatalf("OpenReset of an ended link = %v, want ErrNoReset", err)
	}
	if _, err := store.ResetPassword(ctx, ended, newPassword); !errors.Is(err, ErrNoReset) {
		t.Fatalf("ResetPassword with an ended link = %v, want ErrNoReset", err)
	}

	// Making one removes those that ended
	if _, _, err := store.MakeResetLink(ctx, ada.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM password_resets WHERE user_id = $1`, bo.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d ended links left (err %v), want 0", left, err)
	}
}

// People sharing one link: one of them sets the password, and the others hear the link has been used.
func TestAResetLinkIsUsedOnce(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	_, token, err := store.MakeResetLink(t.Context(), ada.ID)
	if err != nil {
		t.Fatal(err)
	}

	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() { _, errs[i] = store.ResetPassword(t.Context(), token, newPassword) })
	}
	wg.Wait()

	reset := 0
	for _, err := range errs {
		switch {
		case err == nil:
			reset++
		case !errors.Is(err, ErrNoReset):
			t.Errorf("ResetPassword = %v, want nil or ErrNoReset", err)
		}
	}
	if reset != 1 {
		t.Fatalf("%d calls reset the password, want 1", reset)
	}
}

// Someone using a reset link while an admin removes the account: whatever the order, both finish, and the account is
// gone, as is the link.
func TestResettingWhileTheAccountIsRemoved(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()
	// Hashed beforehand, so the writes race
	var errs validation.Errors
	hash, err := hashPassword(newPassword, &errs)
	if err != nil {
		t.Fatal(err)
	}

	for round := range 20 {
		bo := joined(t, store, ada.ID, "bo@example.com", RoleViewer)
		_, token, err := store.MakeResetLink(ctx, bo.ID)
		if err != nil {
			t.Fatal(err)
		}
		var resetErr, removeErr error
		var wg sync.WaitGroup
		wg.Go(func() { _, resetErr = store.resetPassword(ctx, token, hash) })
		wg.Go(func() { removeErr = store.Remove(ctx, bo.ID) })
		wg.Wait()
		if removeErr != nil || (resetErr != nil && !errors.Is(resetErr, ErrNoReset)) {
			t.Fatalf("round %d: Remove = %v, resetPassword = %v", round, removeErr, resetErr)
		}
		if _, err := store.OpenReset(ctx, token); !errors.Is(err, ErrNoReset) {
			t.Fatalf("round %d: the link = %v, want ErrNoReset", round, err)
		}
	}
}

func TestByEmail(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "Ada@Example.com")
	if u, err := store.ByEmail(t.Context(), " ada@example.COM\n"); err != nil || u.ID != ada.ID {
		t.Fatalf("ByEmail = %+v, %v", u, err)
	}
	if _, err := store.ByEmail(t.Context(), "bo@example.com"); !errors.Is(err, ErrNoUser) {
		t.Fatalf("ByEmail of no one = %v, want ErrNoUser", err)
	}
}
