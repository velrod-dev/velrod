package users

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
)

func TestAttemptsAreThrottledPerEmail(t *testing.T) {
	s := NewSignIn(nil)
	now := time.Now()
	for i := range maxAttempts {
		if wait := s.attempt(keyOf("ada@example.com"), now.Add(time.Duration(i)*time.Minute)); wait != 0 {
			t.Fatalf("attempt %d waits %v", i+1, wait)
		}
	}
	later := now.Add(10 * time.Minute)
	if wait := s.attempt(keyOf("ada@example.com"), later); wait != attemptWindow-10*time.Minute {
		t.Fatalf("attempt %d waits %v, want until the window closes", maxAttempts+1, wait)
	}
	if wait := s.attempt(keyOf("bo@example.com"), later); wait != 0 {
		t.Fatalf("another email waits %v", wait)
	}
	if wait := s.attempt(keyOf("ada@example.com"), now.Add(attemptWindow)); wait != 0 {
		t.Fatalf("once the window closed, waits %v", wait)
	}
}

// keyOf is how the throttle knows an email.
func keyOf(email string) [sha256.Size]byte { return sha256.Sum256([]byte(email)) }

func TestTheThrottleForgetsClosedWindows(t *testing.T) {
	s := NewSignIn(nil)
	now := time.Now()
	for i := range 1000 {
		s.attempt(keyOf(fmt.Sprintf("%d@example.com", i)), now)
	}
	s.attempt(keyOf("open@example.com"), now.Add(attemptWindow-time.Second))
	s.attempt(keyOf("new@example.com"), now.Add(attemptWindow))
	if len(s.attempts) != 2 || len(s.opened) != 2 {
		t.Fatalf("holds %d emails in %d windows, want the 2 with open windows", len(s.attempts), len(s.opened))
	}
}

// However many emails are tried at once, the throttle keeps at most maxEmails, forgetting the window opened longest
// ago, and each attempt costs the same.
func TestTheThrottleHoldsAtMostMaxEmails(t *testing.T) {
	s := NewSignIn(nil)
	now := time.Now()
	for range maxAttempts {
		s.attempt(keyOf("first@example.com"), now)
	}
	if wait := s.attempt(keyOf("first@example.com"), now); wait == 0 {
		t.Fatal("the first email isn't throttled")
	}
	start := time.Now()
	for i := range 2 * maxEmails {
		s.attempt(keyOf(fmt.Sprintf("%d@example.com", i)), now.Add(time.Second))
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("%d attempts took %v", 2*maxEmails, took)
	}
	if len(s.attempts) != maxEmails || len(s.opened) != maxEmails {
		t.Fatalf("holds %d emails in %d windows, want %d", len(s.attempts), len(s.opened), maxEmails)
	}
	if _, ok := s.attempts[keyOf(fmt.Sprintf("%d@example.com", 2*maxEmails-1))]; !ok {
		t.Fatal("the newest email was dropped")
	}
	if wait := s.attempt(keyOf("first@example.com"), now.Add(time.Second)); wait != 0 {
		t.Fatalf("the oldest email still waits %v, want its window dropped", wait)
	}
}

// newUser stores an account with password, as the first admin, for tests that need one.
func newUser(t *testing.T, pool *pgxpool.Pool, email string) User {
	t.Helper()
	first := NewFirstAdmin(NewStore(pool))
	in, err := first.Create(t.Context(), first.Code(), New{Email: email, Name: "Ada", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	return in.User
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestSignInChecksTheEmailAndPassword(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ada := newUser(t, pool, "Ada@Example.com")
	ctx := t.Context()

	for _, c := range []struct {
		name, email, password string
		want                  error
	}{
		{"right", "Ada@Example.com", password, nil},
		{"the email in another case, with spaces", " ada@example.COM ", password, nil},
		{"a wrong password", "ada@example.com", password + "!", ErrWrongCredentials},
		{"no such account", "bo@example.com", password, ErrWrongCredentials},
	} {
		t.Run(c.name, func(t *testing.T) {
			checked, err := NewSignIn(NewStore(pool)).Check(ctx, c.email, c.password)
			if !errors.Is(err, c.want) || c.want == nil && (checked.User.ID != ada.ID || checked.hash == "") {
				t.Fatalf("Check = %+v, %v, want %v", checked, err, c.want)
			}
		})
	}
}

func TestSignInThrottlesWrongAttempts(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	newUser(t, pool, "ada@example.com")
	ctx := t.Context()
	s := NewSignIn(NewStore(pool))

	// Signing in starts the count again
	for range maxAttempts - 1 {
		if _, err := s.Check(ctx, "ada@example.com", "wrong"); !errors.Is(err, ErrWrongCredentials) {
			t.Fatal(err)
		}
	}
	if _, err := s.Check(ctx, "ada@example.com", password); err != nil {
		t.Fatal(err)
	}
	for range maxAttempts {
		if _, err := s.Check(ctx, "ADA@example.com", "wrong"); !errors.Is(err, ErrWrongCredentials) {
			t.Fatal(err)
		}
	}
	// Now even the right password waits, so guessing gets nowhere
	var throttled *ThrottledError
	if _, err := s.Check(ctx, "ada@example.com", password); !errors.As(err, &throttled) || throttled.RetryAfter <= 0 {
		t.Fatalf("Check after %d wrong attempts = %v, want a *ThrottledError", maxAttempts, err)
	}
	// An email without an account is throttled alike, so throttling tells no one which emails have one
	for range maxAttempts {
		_, _ = s.Check(ctx, "bo@example.com", "wrong")
	}
	if _, err := s.Check(ctx, "bo@example.com", "wrong"); !errors.As(err, &throttled) {
		t.Fatalf("Check of an email without an account = %v, want a *ThrottledError", err)
	}
}

// Attempts made at once are counted as they start, so they can't get past the limit together.
func TestSignInThrottlesAttemptsMadeAtOnce(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	newUser(t, pool, "ada@example.com")
	s := NewSignIn(NewStore(pool))

	const racers = 4 * maxAttempts
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() { _, errs[i] = s.Check(t.Context(), "ada@example.com", "wrong") })
	}
	wg.Wait()
	checked, throttled := 0, 0
	for _, err := range errs {
		var te *ThrottledError
		switch {
		case errors.Is(err, ErrWrongCredentials):
			checked++
		case errors.As(err, &te):
			throttled++
		default:
			t.Errorf("Check = %v", err)
		}
	}
	if checked != maxAttempts || throttled != racers-maxAttempts {
		t.Fatalf("%d checked and %d throttled, want %d and %d", checked, throttled, maxAttempts, racers-maxAttempts)
	}
}

// An email without an account takes about as long to refuse as a wrong password, which hashes.
func TestSignInTakesAsLongWithoutAnAccount(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	newUser(t, pool, "ada@example.com")
	ctx := t.Context()
	timed := func(email string) time.Duration {
		var total time.Duration
		for range 3 {
			s := NewSignIn(NewStore(pool))
			s.dummy() // made once per process, not per attempt
			start := time.Now()
			_, _ = s.Check(ctx, email, "wrong")
			total += time.Since(start)
		}
		return total
	}
	wrongPassword, noAccount := timed("ada@example.com"), timed("bo@example.com")
	if noAccount < wrongPassword/2 {
		t.Fatalf("an email without an account took %v, a wrong password %v", noAccount, wrongPassword)
	}
}
