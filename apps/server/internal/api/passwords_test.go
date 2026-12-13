package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

const passwordChange = `{"currentPassword":"correct horse battery staple","password":"a different horse battery staple"}`

// The current password is checked as signing in checks it, and the session it was changed from stays.
func TestChangePassword(t *testing.T) {
	credentials, fake := &fakeCredentials{}, &fakeUsers{}
	rec := do(t, handler(Stores{Credentials: credentials, Users: fake}), http.MethodPost, "/api/v1/session/password", passwordChange)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if credentials.email != testUser.Email || credentials.password != "correct horse battery staple" {
		t.Errorf("checked %q with %q", credentials.email, credentials.password)
	}
	if fake.id != testUser.ID || fake.password != "a different horse battery staple" || fake.keep != testToken {
		t.Errorf("store got %v, %q, keeping %q", fake.id, fake.password, fake.keep)
	}
}

func TestChangePasswordErrors(t *testing.T) {
	t.Run("wrong current password", func(t *testing.T) {
		// A 400 marking the field, never a 401, which would sign the dashboard out
		rec := do(t, handler(Stores{Credentials: &fakeCredentials{err: users.ErrWrongCredentials}}), http.MethodPost, "/api/v1/session/password", passwordChange)
		if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || !slices.Equal(fieldNames(p), []string{"currentPassword"}) {
			t.Fatalf("status %d, problem %+v", rec.Code, p)
		}
	})
	t.Run("current password changed since its check", func(t *testing.T) {
		// As by a reset, which the change must not undo
		rec := do(t, handler(Stores{Credentials: &fakeCredentials{}, Users: &fakeUsers{err: users.ErrWrongCredentials}}), http.MethodPost, "/api/v1/session/password", passwordChange)
		if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || !slices.Equal(fieldNames(p), []string{"currentPassword"}) {
			t.Fatalf("status %d, problem %+v", rec.Code, p)
		}
	})
	t.Run("too many attempts", func(t *testing.T) {
		throttled := &fakeCredentials{err: &users.ThrottledError{RetryAfter: 90 * time.Second}}
		rec := do(t, handler(Stores{Credentials: throttled}), http.MethodPost, "/api/v1/session/password", passwordChange)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "90" {
			t.Fatalf("status %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
		}
	})
	t.Run("invalid new password", func(t *testing.T) {
		invalid := &fakeUsers{err: &validation.Error{Fields: []validation.FieldError{{Field: "password", Message: "bad"}}}}
		rec := do(t, handler(Stores{Credentials: &fakeCredentials{}, Users: invalid}), http.MethodPost, "/api/v1/session/password", passwordChange)
		if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || !slices.Equal(fieldNames(p), []string{"password"}) {
			t.Fatalf("status %d, problem %+v", rec.Code, p)
		}
	})
	t.Run("account removed meanwhile", func(t *testing.T) {
		rec := do(t, handler(Stores{Credentials: &fakeCredentials{}, Users: &fakeUsers{err: users.ErrNoUser}}), http.MethodPost, "/api/v1/session/password", passwordChange)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", rec.Code)
		}
	})
}

// An admin gets the link's token this once.
func TestCreatePasswordReset(t *testing.T) {
	fake := &fakeUsers{}
	rec := do(t, handler(Stores{Users: fake}), http.MethodPost, "/api/v1/users/"+testReset.User.ID.String()+"/password-reset", "")
	var got CreatedPasswordReset
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusCreated || err != nil {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if got.Token != "the-reset-token" || got.Reset.User.ID != testReset.User.ID || got.Reset.ExpiresAt.Location() != time.UTC || fake.id != testReset.User.ID {
		t.Errorf("got %+v, store got %v", got, fake.id)
	}
	problemFor(t, users.ErrNoUser, http.MethodPost, "/api/v1/users/"+testReset.User.ID.String()+"/password-reset", "", true, http.StatusNotFound)
}

// Whoever has a link sees whose account it's for, signed in or not.
func TestFindPasswordReset(t *testing.T) {
	fake := &fakeUsers{}
	rec := doSignedOut(t, handler(Stores{Users: fake}), http.MethodPost, "/api/v1/password-resets/find", `{"token":"the-reset-token"}`)
	var got PasswordReset
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.User.Email != "bo@example.com" || fake.token != "the-reset-token" {
		t.Fatalf("status %d, body %s, store got %q", rec.Code, rec.Body.String(), fake.token)
	}
	if p := problemFor(t, users.ErrNoReset, http.MethodPost, "/api/v1/password-resets/find", `{"token":"x"}`, false, http.StatusNotFound); p.Title != "Reset link ended" {
		t.Errorf("problem = %+v", p)
	}
}

// Using a link signs its account in, in place of any session the browser held.
func TestResetPassword(t *testing.T) {
	fake, sessions := &fakeUsers{}, newFakeSessions()
	body := `{"token":"the-reset-token","password":"a different horse battery staple"}`
	rec := do(t, handler(Stores{Users: fake, Sessions: sessions}), http.MethodPost, "/api/v1/password-resets/accept", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if fake.token != "the-reset-token" || fake.password != "a different horse battery staple" {
		t.Errorf("store got %q and %q", fake.token, fake.password)
	}
	wantSessionCookie(t, rec, "new-session-1")
	if !slices.Contains(sessions.ended, testToken) {
		t.Errorf("ended sessions %v, want the browser's earlier one", sessions.ended)
	}
	var got Session
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.User.ID != testReset.User.ID {
		t.Errorf("session = %+v (err %v)", got, err)
	}
	if strings.Contains(rec.Body.String(), "password") {
		t.Errorf("the response mentions the password: %s", rec.Body.String())
	}
	problemFor(t, users.ErrNoReset, http.MethodPost, "/api/v1/password-resets/accept", body, false, http.StatusNotFound)
	problemFor(t, &validation.Error{Fields: []validation.FieldError{{Field: "password", Message: "bad"}}},
		http.MethodPost, "/api/v1/password-resets/accept", body, false, http.StatusBadRequest, "password")
}
