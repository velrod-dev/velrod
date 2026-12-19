package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// testToken is the session the tests' requests are signed in with, as testUser, an admin. viewerToken and
// operatorToken sign in people with those roles.
const (
	testToken     = "test-session-token"
	viewerToken   = "viewer-session-token"
	operatorToken = "operator-session-token"
)

var testUser = users.User{ID: uuid.MustParse("01a26b77-2c86-7304-ad8e-901d0e0edb28"), Email: "ada@example.com", Name: "Ada",
	Role: users.RoleAdmin, CreatedAt: time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)}

type fakeSessions struct {
	mu      sync.Mutex
	users   map[string]users.User
	started []string
	ended   []string
	err     error
	// startErr is what StartSession returns, as when the password changed since it was checked
	startErr error
}

func newFakeSessions() *fakeSessions {
	viewer, operator := testUser, testUser
	viewer.Role, operator.Role = users.RoleViewer, users.RoleOperator
	return &fakeSessions{users: map[string]users.User{testToken: testUser, viewerToken: viewer, operatorToken: operator}}
}

func (f *fakeSessions) StartSession(_ context.Context, c users.Credential) (users.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return users.Session{}, f.startErr
	}
	token := fmt.Sprintf("new-session-%d", len(f.started)+1)
	f.started = append(f.started, token)
	f.users[token] = c.User
	return users.Session{User: c.User, Token: token}, nil
}

func (f *fakeSessions) SessionUser(_ context.Context, token string) (users.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return users.User{}, f.err
	}
	u, ok := f.users[token]
	if !ok {
		return users.User{}, users.ErrNoSession
	}
	return u, nil
}

func (f *fakeSessions) EndSession(_ context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = append(f.ended, token)
	delete(f.users, token)
	return nil
}

type fakeCredentials struct {
	email, password string
	err             error
}

func (f *fakeCredentials) Check(_ context.Context, email, password string) (users.Credential, error) {
	f.email, f.password = email, password
	return users.Credential{User: testUser}, f.err
}

// samplePath fills a contract path's parameters, which are all UUIDs.
func samplePath(path string) string {
	return regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, "01a26b86-a5c1-780d-90df-e825619658fd")
}

// Every operation the contract has refuses a request without a session, but the few it marks public, so no route can
// be added that's open by mistake.
func TestEveryOperationButThePublicOnesNeedsASession(t *testing.T) {
	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	if scheme := spec.Components.SecuritySchemes["session"].Value; scheme.In != "cookie" || scheme.Name != sessionCookie {
		t.Fatalf("the contract's session scheme is a %s named %s, want the cookie %s", scheme.In, scheme.Name, sessionCookie)
	}
	h := handler(Stores{})
	var public, ids []string
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			ids = append(ids, strings.ToLower(op.OperationID))
			documents401 := op.Responses.Status(http.StatusUnauthorized) != nil
			if operationAccess()[strings.ToLower(op.OperationID)].public {
				public = append(public, strings.ToLower(op.OperationID))
				continue
			}
			if !documents401 {
				t.Errorf("%s needs a session, but the contract doesn't say it can answer 401", op.OperationID)
			}
			body := ""
			if op.RequestBody != nil {
				body = "{}"
			}
			rec := doSignedOut(t, h, method, samplePath(path), body)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s without a session: status %d, want 401", method, path, rec.Code)
				continue
			}
			if p := decodeProblem(t, rec); p.Title != "Sign in first" {
				t.Errorf("%s: problem %+v", op.OperationID, p)
			}
		}
	}
	slices.Sort(public)
	if want := []string{"acceptinvite", "checksetupcode", "createfirstadmin", "findinvite", "findpasswordreset", "getfirstadmin", "getliveness", "getreadiness",
		"resetpassword", "signin", "signout"}; !slices.Equal(public, want) {
		t.Errorf("public operations = %v, want %v", public, want)
	}
	// Middleware matches IDs ignoring case, so no two may differ only in case
	slices.Sort(ids)
	if len(slices.Compact(ids)) != len(ids) {
		t.Error("two operation IDs differ only in case")
	}
}

func TestAnEndedSessionIsRefused(t *testing.T) {
	h := handler(Stores{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "ended-session"})
	if rec := send(h, req, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/clusters", ""); rec.Code != http.StatusOK {
		t.Fatalf("signed in: status %d, want 200", rec.Code)
	}
}

func TestASessionStoreFailureIsAGenericError(t *testing.T) {
	sessions := newFakeSessions()
	sessions.err = errors.New("database down")
	rec := do(t, handler(Stores{Sessions: sessions}), http.MethodGet, "/api/v1/clusters", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "database down") {
		t.Fatalf("status %d, problem %+v", rec.Code, p)
	}
}

func TestGetSession(t *testing.T) {
	h := handler(Stores{})
	rec := do(t, h, http.MethodGet, "/api/v1/session", "")
	var got Session
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.User.ID != testUser.ID || got.User.Role != Admin {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if rec := doSignedOut(t, h, http.MethodGet, "/api/v1/session", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: status %d, want 401", rec.Code)
	}
}

// wantSessionCookie checks that rec sets the session cookie to token, as only this host's HTTPS pages may send it, or
// removes it when token is empty.
func wantSessionCookie(t *testing.T, rec interface{ Result() *http.Response }, token string) {
	t.Helper()
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("set %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	maxAge := int(users.SessionLifetime.Seconds())
	if token == "" {
		maxAge = -1
	}
	if c.Name != sessionCookie || c.Value != token || c.Path != "/" || c.Domain != "" || !c.Secure || !c.HttpOnly ||
		c.SameSite != http.SameSiteStrictMode || c.MaxAge != maxAge {
		t.Fatalf("cookie %s, want %s=%s for %d seconds", c.String(), sessionCookie, token, maxAge)
	}
}

func TestSignIn(t *testing.T) {
	sessions, credentials := newFakeSessions(), &fakeCredentials{}
	h := handler(Stores{Sessions: sessions, Credentials: credentials})
	// Signed in already, as testUser: that session ends, so each sign-in starts afresh
	rec := do(t, h, http.MethodPost, "/api/v1/session", `{"email":"Ada@Example.com","password":"correct horse battery staple"}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if credentials.email != "Ada@Example.com" || credentials.password != "correct horse battery staple" {
		t.Errorf("checked %q and %q", credentials.email, credentials.password)
	}
	wantSessionCookie(t, rec, "new-session-1")
	if !slices.Equal(sessions.ended, []string{testToken}) {
		t.Errorf("ended %v, want the session the browser held", sessions.ended)
	}
	var got Session
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.User.Email != testUser.Email {
		t.Errorf("body %s", rec.Body.String())
	}
}

func TestSignInErrors(t *testing.T) {
	for _, c := range []struct {
		name, body string
		err        error
		status     int
		title      string
	}{
		{"wrong", `{"email":"ada@example.com","password":"nope"}`, users.ErrWrongCredentials, http.StatusUnauthorized, "Wrong email or password"},
		{"throttled", `{"email":"ada@example.com","password":"nope"}`, &users.ThrottledError{RetryAfter: 14*time.Minute + time.Second},
			http.StatusTooManyRequests, "Too many attempts"},
		{"not JSON", `email=ada`, nil, http.StatusBadRequest, "Malformed request"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := doSignedOut(t, handler(Stores{Credentials: &fakeCredentials{err: c.err}}), http.MethodPost, "/api/v1/session", c.body)
			if p := decodeProblem(t, rec); rec.Code != c.status || p.Title != c.title {
				t.Fatalf("status %d, problem %+v", rec.Code, p)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatal("set a cookie without signing in")
			}
		})
	}
	// A reset between the check and the session: the password is wrong by then, and nothing starts
	changed := newFakeSessions()
	changed.startErr = users.ErrWrongCredentials
	rec := doSignedOut(t, handler(Stores{Credentials: &fakeCredentials{}, Sessions: changed}), http.MethodPost, "/api/v1/session",
		`{"email":"ada@example.com","password":"the old one"}`)
	if p := decodeProblem(t, rec); rec.Code != http.StatusUnauthorized || p.Title != "Wrong email or password" || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("a password changed since its check: status %d, problem %+v, cookies %v", rec.Code, p, rec.Result().Cookies())
	}

	rec = doSignedOut(t, handler(Stores{Credentials: &fakeCredentials{err: &users.ThrottledError{RetryAfter: 14*time.Minute + 1500*time.Millisecond}}}),
		http.MethodPost, "/api/v1/session", `{"email":"ada@example.com","password":"nope"}`)
	if p := decodeProblem(t, rec); rec.Header().Get("Retry-After") != "842" || p.Detail == nil || !strings.HasSuffix(*p.Detail, "Try again in 15 minutes.") {
		t.Fatalf("Retry-After %q, problem %+v", rec.Header().Get("Retry-After"), p)
	}
}

func TestSignOut(t *testing.T) {
	sessions := newFakeSessions()
	h := handler(Stores{Sessions: sessions})
	rec := do(t, h, http.MethodDelete, "/api/v1/session", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
	wantSessionCookie(t, rec, "")
	if !slices.Equal(sessions.ended, []string{testToken}) {
		t.Fatalf("ended %v, want the session the browser held", sessions.ended)
	}
	// Signing out without a session, as after it ended, still removes the cookie
	rec = doSignedOut(t, h, http.MethodDelete, "/api/v1/session", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("signed out: status %d", rec.Code)
	}
	wantSessionCookie(t, rec, "")
}

func TestAPIAnswersAreNotStored(t *testing.T) {
	if rec := do(t, handler(Stores{}), http.MethodGet, "/api/v1/session", ""); rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}

func TestATooLargeBodyIsRefused(t *testing.T) {
	body := `{"email":"ada@example.com","password":"` + strings.Repeat("a", maxBodyBytes) + `"}`
	rec := doSignedOut(t, handler(Stores{Credentials: &fakeCredentials{}}), http.MethodPost, "/api/v1/session", body)
	if p := decodeProblem(t, rec); rec.Code != http.StatusRequestEntityTooLarge || p.Title != "Request too large" {
		t.Fatalf("status %d, problem %+v", rec.Code, p)
	}
}
