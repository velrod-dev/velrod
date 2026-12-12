package users

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestUsersAreListedByName(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	cy := joined(t, store, ada.ID, "Cy@example.com", RoleOperator)
	bo := joined(t, store, ada.ID, "bo@example.com", RoleViewer)

	users, err := store.Users(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Named as their emails, but for Ada
	if len(users) != 3 || users[0].ID != ada.ID || users[1].ID != bo.ID || users[2].ID != cy.ID {
		t.Fatalf("Users = %+v, want Ada, Bo, Cy", users)
	}
}

func TestChangeRole(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	bo := joined(t, store, ada.ID, "bo@example.com", RoleViewer)
	ctx := t.Context()

	if _, err := store.ChangeRole(ctx, bo.ID, "owner"); !isInvalid(err, "role") {
		t.Fatalf("ChangeRole to owner = %v, want it invalid", err)
	}
	if _, err := store.ChangeRole(ctx, uuid.New(), RoleViewer); !errors.Is(err, ErrNoUser) {
		t.Fatalf("ChangeRole of no one = %v, want ErrNoUser", err)
	}
	if _, err := store.ChangeRole(ctx, ada.ID, RoleOperator); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("ChangeRole of the only admin = %v, want ErrLastAdmin", err)
	}
	// Staying an admin is no change
	if u, err := store.ChangeRole(ctx, ada.ID, RoleAdmin); err != nil || u.Role != RoleAdmin {
		t.Fatalf("ChangeRole of the only admin to admin = %+v, %v", u, err)
	}

	if u, err := store.ChangeRole(ctx, bo.ID, RoleAdmin); err != nil || u.ID != bo.ID || u.Role != RoleAdmin {
		t.Fatalf("ChangeRole of Bo to admin = %+v, %v", u, err)
	}
	// Bo's sessions see the role from their next request
	token, err := store.StartSession(ctx, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, bosLink, err := store.Invite(ctx, bo.ID, NewInvite{Email: "cy@example.com", Role: RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Invite(ctx, ada.ID, NewInvite{Email: "dee@example.com", Role: RoleViewer}); err != nil {
		t.Fatal(err)
	}

	if u, err := store.ChangeRole(ctx, bo.ID, RoleViewer); err != nil || u.Role != RoleViewer {
		t.Fatalf("ChangeRole of Bo back to viewer = %+v, %v", u, err)
	}
	if u, err := store.SessionUser(ctx, token); err != nil || u.Role != RoleViewer {
		t.Fatalf("Bo's session = %+v, %v, want a viewer", u, err)
	}
	// What Bo invited people as goes with the admin role, and Ada's invitations stay
	if _, err := store.OpenInvite(ctx, bosLink); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("Bo's invitation after Bo stopped being an admin: %v, want ErrNoInvite", err)
	}
	if invites, err := store.Invites(ctx); err != nil || len(invites) != 1 || invites[0].Email != "dee@example.com" {
		t.Fatalf("Invites = %+v, %v, want only Ada's", invites, err)
	}
}

func TestRemove(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ada := newUser(t, pool, "ada@example.com")
	bo := joined(t, store, ada.ID, "bo@example.com", RoleAdmin)
	ctx := t.Context()

	if err := store.Remove(ctx, uuid.New()); !errors.Is(err, ErrNoUser) {
		t.Fatalf("Remove of no one = %v, want ErrNoUser", err)
	}
	token, err := store.StartSession(ctx, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Invite(ctx, bo.ID, NewInvite{Email: "cy@example.com", Role: RoleViewer}); err != nil {
		t.Fatal(err)
	}

	if err := store.Remove(ctx, bo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SessionUser(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Bo's session after removal = %v, want ErrNoSession", err)
	}
	if invites, err := store.Invites(ctx); err != nil || len(invites) != 0 {
		t.Fatalf("Invites = %+v, %v, want Bo's gone", invites, err)
	}
	if err := store.Remove(ctx, ada.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("Remove of the only admin = %v, want ErrLastAdmin", err)
	}
	if users, err := store.Users(ctx); err != nil || len(users) != 1 || users[0].ID != ada.ID {
		t.Fatalf("Users = %+v, %v, want only Ada", users, err)
	}
}

// Admins all removed or made operators at once: every one but one goes, whatever the order.
func TestAnAdminAlwaysRemains(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool)
	ctx := t.Context()
	admins := []User{newUser(t, pool, "admin0@example.com")}

	const count, rounds = 4, 10
	for round := range rounds {
		for len(admins) < count {
			admins = append(admins, joined(t, store, admins[0].ID, fmt.Sprintf("admin%d.%d@example.com", len(admins), round), RoleAdmin))
		}
		errs := make([]error, count)
		var wg sync.WaitGroup
		for i, admin := range admins {
			wg.Go(func() {
				if i%2 == 0 {
					errs[i] = store.Remove(ctx, admin.ID)
				} else {
					_, errs[i] = store.ChangeRole(ctx, admin.ID, RoleOperator)
				}
			})
		}
		wg.Wait()

		var refused []User
		for i, err := range errs {
			switch {
			case errors.Is(err, ErrLastAdmin):
				refused = append(refused, admins[i])
			case err != nil:
				t.Fatalf("round %d: %v", round, err)
			}
		}
		var left int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE role = 'admin'`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if len(refused) != 1 || left != 1 {
			t.Fatalf("round %d: %d refused and %d admins left, want 1 and 1", round, len(refused), left)
		}
		admins = refused
	}
}
