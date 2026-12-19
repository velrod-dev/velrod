package users

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestFirstAdmin(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	first := NewFirstAdmin(NewStore(pool))
	ctx := t.Context()
	admin := New{Email: " Ada@Example.com", Name: "Ada Lovelace", Password: password}

	needed := func(want bool) {
		t.Helper()
		if got, err := first.Needed(ctx); err != nil || got != want {
			t.Fatalf("Needed = %v, %v, want %v", got, err, want)
		}
	}
	needed(true)

	code := first.Code()
	wrong := code[:len(code)-1] + "?"
	for _, c := range []string{wrong, ""} {
		if err := first.Check(ctx, c); !errors.Is(err, ErrWrongSetupCode) {
			t.Fatalf("Check(%q) = %v, want ErrWrongSetupCode", c, err)
		}
	}
	// The code as someone might paste it from the log
	if err := first.Check(ctx, "  "+strings.ToLower(code)+"\n"); err != nil {
		t.Fatalf("Check with the right code = %v, want nil", err)
	}
	if _, err := first.Create(ctx, wrong, admin); !errors.Is(err, ErrWrongSetupCode) {
		t.Fatalf("Create with a wrong code = %v, want ErrWrongSetupCode", err)
	}
	if _, err := first.Create(ctx, "", admin); !errors.Is(err, ErrWrongSetupCode) {
		t.Fatalf("Create with no code = %v, want ErrWrongSetupCode", err)
	}
	if _, err := first.Create(ctx, first.Code(), New{Email: "ada", Name: "Ada", Password: password}); !isInvalid(err, "email") {
		t.Fatalf("Create with an invalid email = %v, want it invalid", err)
	}
	needed(true)

	// The code as someone might paste it from the log
	in, err := first.Create(ctx, "  "+strings.ToLower(first.Code())+"\n", admin)
	if err != nil {
		t.Fatal(err)
	}
	u := in.User
	if signedIn, err := first.store.SessionUser(ctx, in.Token); err != nil || signedIn.ID != u.ID {
		t.Fatalf("the first admin's session = %+v, %v, want them signed in", signedIn, err)
	}
	if u.ID.Version() != 7 || u.Email != "Ada@Example.com" || u.Name != "Ada Lovelace" || u.Role != RoleAdmin || u.CreatedAt.IsZero() {
		t.Fatalf("created %+v", u)
	}
	var hash string
	if err := pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, u.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if ok, err := passwords.Match(password, hash); err != nil || !ok {
		t.Fatalf("the stored hash doesn't match the password: %v, %v", ok, err)
	}
	needed(false)

	if err := first.Check(ctx, code); !errors.Is(err, ErrHasUsers) {
		t.Fatalf("Check once there's an admin = %v, want ErrHasUsers", err)
	}
	// The code is looked at first, so a wrong one says nothing about whether there's an admin
	if err := first.Check(ctx, wrong); !errors.Is(err, ErrWrongSetupCode) {
		t.Fatalf("Check with a wrong code once there's an admin = %v, want ErrWrongSetupCode", err)
	}
	if _, err := first.Create(ctx, first.Code(), New{Email: "bo@example.com", Name: "Bo", Password: password}); !errors.Is(err, ErrHasUsers) {
		t.Fatalf("Create once there's an admin = %v, want ErrHasUsers", err)
	}
}

// People racing to be first: one wins, and the others hear there's an admin.
func TestFirstAdminIsCreatedOnce(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	first := NewFirstAdmin(NewStore(pool))

	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			_, errs[i] = first.Create(t.Context(), first.Code(), New{Email: fmt.Sprintf("admin%d@example.com", i), Name: "Admin", Password: password})
		})
	}
	wg.Wait()

	created := 0
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, ErrHasUsers):
			t.Errorf("Create = %v, want nil or ErrHasUsers", err)
		}
	}
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if created != 1 || count != 1 {
		t.Fatalf("%d calls created an admin and %d accounts exist, want 1 and 1", created, count)
	}
}

func isInvalid(err error, field string) bool {
	invalid, ok := errors.AsType[*validation.Error](err)
	return ok && len(invalid.Fields) == 1 && invalid.Fields[0].Field == field
}
