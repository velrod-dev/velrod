package users

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// joined has by invite email as role, and accepts it, returning the new account.
func joined(t *testing.T, store *Store, by uuid.UUID, email string, role Role) User {
	t.Helper()
	_, token, err := store.Invite(t.Context(), by, NewInvite{Email: email, Role: role})
	if err != nil {
		t.Fatal(err)
	}
	in, err := store.Join(t.Context(), token, Joining{Name: email, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	return in.User
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestInvite(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "Ada@Example.com")
	ctx := t.Context()

	_, _, err := store.Invite(ctx, ada.ID, NewInvite{Email: "bo", Role: "owner"})
	if invalid, ok := errors.AsType[*validation.Error](err); !ok || len(invalid.Fields) != 2 ||
		invalid.Fields[0].Field != "email" || invalid.Fields[1].Field != "role" {
		t.Fatalf("Invite with a bad email and role = %v, want both invalid", err)
	}
	if _, _, err := store.Invite(ctx, ada.ID, NewInvite{Email: " ada@example.COM", Role: RoleViewer}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("Invite for Ada's email = %v, want ErrEmailTaken", err)
	}
	viewer := joined(t, store, ada.ID, "viewer@example.com", RoleViewer)
	if _, _, err := store.Invite(ctx, viewer.ID, NewInvite{Email: "bo@example.com", Role: RoleAdmin}); !errors.Is(err, ErrNotAdmin) {
		t.Fatalf("Invite from a viewer = %v, want ErrNotAdmin", err)
	}

	invite, token, err := store.Invite(ctx, ada.ID, NewInvite{Email: " Bo@Example.com\t", Role: RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	if invite.ID.Version() != 7 || invite.Email != "Bo@Example.com" || invite.Role != RoleOperator || invite.InvitedBy != "Ada" ||
		invite.ExpiresAt.Sub(invite.CreatedAt) != InviteLifetime || len(token) != tokenLength {
		t.Fatalf("Invite = %+v and a token of %d characters", invite, len(token))
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM invites WHERE id = $1`, invite.ID).Scan(&stored); err != nil || string(stored) == token {
		t.Fatalf("stored %q (err %v), want the token's hash", stored, err)
	}
	if open, err := store.OpenInvite(ctx, token); err != nil || open != invite {
		t.Fatalf("OpenInvite = %+v, %v, want %+v", open, err, invite)
	}
	for _, bad := range []string{"", "short", newToken()} {
		if _, err := store.OpenInvite(ctx, bad); !errors.Is(err, ErrNoInvite) {
			t.Errorf("OpenInvite(%q) = %v, want ErrNoInvite", bad, err)
		}
	}

	// Inviting the same person again replaces the invitation, and its link
	again, newer, err := store.Invite(ctx, ada.ID, NewInvite{Email: "bo@example.com", Role: RoleViewer})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenInvite(ctx, token); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("the replaced link: %v, want ErrNoInvite", err)
	}
	if open, err := store.OpenInvite(ctx, newer); err != nil || open.Role != RoleViewer || open.Email != "bo@example.com" {
		t.Fatalf("OpenInvite of the new link = %+v, %v", open, err)
	}

	cy, _, err := store.Invite(ctx, ada.ID, NewInvite{Email: "cy@example.com", Role: RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if invites, err := store.Invites(ctx); err != nil || len(invites) != 2 || invites[0].ID != cy.ID || invites[1].ID != again.ID {
		t.Fatalf("Invites = %+v, %v, want Cy's then Bo's", invites, err)
	}

	if err := store.Withdraw(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenInvite(ctx, newer); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("a withdrawn link: %v, want ErrNoInvite", err)
	}
	if err := store.Withdraw(ctx, again.ID); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("Withdraw again = %v, want ErrNoInvite", err)
	}
}

func TestJoin(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()
	_, token, err := store.Invite(ctx, ada.ID, NewInvite{Email: "Bo@Example.com", Role: RoleOperator})
	if err != nil {
		t.Fatal(err)
	}

	// The link is checked before anything else
	if _, err := store.Join(ctx, newToken(), Joining{}); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("Join with a wrong link = %v, want ErrNoInvite", err)
	}
	if _, err := store.Join(ctx, token, Joining{Name: "Bo", Password: "short"}); !isInvalid(err, "password") {
		t.Fatalf("Join with a short password = %v, want it invalid", err)
	}
	// A mistake leaves the invitation open
	if _, err := store.OpenInvite(ctx, token); err != nil {
		t.Fatal(err)
	}

	in, err := store.Join(ctx, token, Joining{Name: " Bo Peep ", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	bo := in.User
	if signedIn, err := store.SessionUser(ctx, in.Token); err != nil || signedIn.ID != bo.ID {
		t.Fatalf("Bo's session = %+v, %v, want them signed in", signedIn, err)
	}
	if bo.Email != "Bo@Example.com" || bo.Name != "Bo Peep" || bo.Role != RoleOperator {
		t.Fatalf("joined as %+v", bo)
	}
	var hash string
	if err := pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, bo.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if ok, err := passwords.Match(password, hash); err != nil || !ok {
		t.Fatalf("the stored hash doesn't match the password: %v, %v", ok, err)
	}
	if _, err := store.Join(ctx, token, Joining{Name: "Bo", Password: password}); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("Join with a used link = %v, want ErrNoInvite", err)
	}
	if invites, err := store.Invites(ctx); err != nil || len(invites) != 0 {
		t.Fatalf("Invites = %+v, %v, want none", invites, err)
	}
}

func TestInvitesEnd(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()
	invite := func(email string, age time.Duration) (Invite, string) {
		t.Helper()
		i, token, err := store.Invite(ctx, ada.ID, NewInvite{Email: email, Role: RoleViewer})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE invites SET created_at = now() - $2::interval WHERE id = $1`, i.ID, age); err != nil {
			t.Fatal(err)
		}
		return i, token
	}

	_, current := invite("bo@example.com", InviteLifetime-time.Minute)
	ended, token := invite("cy@example.com", InviteLifetime+time.Second)
	if _, err := store.OpenInvite(ctx, current); err != nil {
		t.Fatalf("an invitation a minute from its end: %v", err)
	}
	if _, err := store.OpenInvite(ctx, token); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("OpenInvite of an ended invitation = %v, want ErrNoInvite", err)
	}
	if _, err := store.Join(ctx, token, Joining{Name: "Cy", Password: password}); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("Join with an ended invitation = %v, want ErrNoInvite", err)
	}
	if err := store.Withdraw(ctx, ended.ID); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("Withdraw of an ended invitation = %v, want ErrNoInvite", err)
	}
	if invites, err := store.Invites(ctx); err != nil || len(invites) != 1 || invites[0].Email != "bo@example.com" {
		t.Fatalf("Invites = %+v, %v, want only Bo's", invites, err)
	}

	// Making one removes those that ended, and the email of one that ended can be invited again
	if _, _, err := store.Invite(ctx, ada.ID, NewInvite{Email: "dee@example.com", Role: RoleViewer}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE id = $1`, ended.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d ended invitations left (err %v), want 0", left, err)
	}
}

// People sharing one link: one of them joins, and the others hear it has been used.
func TestAnInviteIsUsedOnce(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	_, token, err := store.Invite(t.Context(), ada.ID, NewInvite{Email: "bo@example.com", Role: RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}

	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			_, errs[i] = store.Join(t.Context(), token, Joining{Name: "Bo", Password: password})
		})
	}
	wg.Wait()

	joined := 0
	for _, err := range errs {
		switch {
		case err == nil:
			joined++
		case !errors.Is(err, ErrNoInvite):
			t.Errorf("Join = %v, want nil or ErrNoInvite", err)
		}
	}
	if users, err := store.Users(t.Context()); err != nil || joined != 1 || len(users) != 2 {
		t.Fatalf("%d calls joined and %d accounts exist (err %v), want 1 and 2", joined, len(users), err)
	}
}

// An admin made a viewer while inviting someone, and while someone accepts one of their invitations: whatever the
// order, none of their invitations stays open, and the others hear it ended or that they can't invite.
func TestInvitesGoWithTheAdminRole(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	ctx := t.Context()

	for round := range 20 {
		bo := joined(t, store, ada.ID, fmt.Sprintf("bo%d@example.com", round), RoleAdmin)
		_, token, err := store.Invite(ctx, bo.ID, NewInvite{Email: fmt.Sprintf("cy%d@example.com", round), Role: RoleAdmin})
		if err != nil {
			t.Fatal(err)
		}
		// Hashed beforehand, so the writes race
		cy, err := New{Email: "cy@example.com", Name: "Cy", Password: password}.normalize()
		if err != nil {
			t.Fatal(err)
		}
		var inviteErr, joinErr, demoteErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, _, inviteErr = store.Invite(ctx, bo.ID, NewInvite{Email: fmt.Sprintf("dee%d@example.com", round), Role: RoleAdmin})
		})
		wg.Go(func() { _, joinErr = store.join(ctx, token, cy) })
		wg.Go(func() { _, demoteErr = store.ChangeRole(ctx, bo.ID, RoleViewer) })
		wg.Wait()

		if demoteErr != nil || (inviteErr != nil && !errors.Is(inviteErr, ErrNotAdmin)) || (joinErr != nil && !errors.Is(joinErr, ErrNoInvite)) {
			t.Fatalf("round %d: ChangeRole = %v, Invite = %v, Join = %v", round, demoteErr, inviteErr, joinErr)
		}
		var open int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE created_by = $1`, bo.ID).Scan(&open); err != nil || open != 0 {
			t.Fatalf("round %d: %d of Bo's invitations open (err %v), want 0", round, open, err)
		}
	}
}
