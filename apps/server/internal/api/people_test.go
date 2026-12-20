package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// fakeUsers records what the handlers asked of it, and answers with err when it's set.
type fakeUsers struct {
	users   []users.User
	invites []users.Invite
	err     error

	id       uuid.UUID
	role     users.Role
	by       uuid.UUID
	invited  users.NewInvite
	token    string
	joining  users.Joining
	password string
	keep     string
}

// Times in UTC, as stores give them from the database, whose pool reads them so
var (
	testCreated = time.Date(2026, 12, 13, 9, 0, 0, 0, time.FixedZone("EET", 2*60*60)).UTC()
	testInvite  = users.Invite{ID: uuid.New(), Email: "bo@example.com", Role: users.RoleOperator, InvitedBy: "Ada",
		CreatedAt: testCreated, ExpiresAt: testCreated.Add(users.InviteLifetime)}
)

func (f *fakeUsers) Users(context.Context) ([]users.User, error) { return f.users, f.err }

func (f *fakeUsers) ChangeRole(_ context.Context, id uuid.UUID, role users.Role) (users.User, error) {
	f.id, f.role = id, role
	return users.User{ID: id, Email: "bo@example.com", Name: "Bo", Role: role, CreatedAt: testCreated}, f.err
}

func (f *fakeUsers) Remove(_ context.Context, id uuid.UUID) error {
	f.id = id
	return f.err
}

func (f *fakeUsers) Invite(_ context.Context, by uuid.UUID, n users.NewInvite) (users.Invite, string, error) {
	f.by, f.invited = by, n
	return testInvite, "the-link-token", f.err
}

func (f *fakeUsers) Invites(context.Context) ([]users.Invite, error) { return f.invites, f.err }

func (f *fakeUsers) Withdraw(_ context.Context, id uuid.UUID) error {
	f.id = id
	return f.err
}

func (f *fakeUsers) OpenInvite(_ context.Context, token string) (users.Invite, error) {
	f.token = token
	return testInvite, f.err
}

func (f *fakeUsers) Join(_ context.Context, token string, j users.Joining) (users.Session, error) {
	f.token, f.joining = token, j
	u := users.User{ID: uuid.New(), Email: "bo@example.com", Name: j.Name, Role: users.RoleOperator, CreatedAt: testCreated}
	return users.Session{User: u, Token: "new-session-1"}, f.err
}

func (f *fakeUsers) ChangePassword(_ context.Context, c users.Credential, password, keep string) error {
	f.id, f.password, f.keep = c.User.ID, password, keep
	return f.err
}

var testReset = users.Reset{User: users.User{ID: uuid.New(), Email: "bo@example.com", Name: "Bo", Role: users.RoleViewer, CreatedAt: testCreated},
	ExpiresAt: testCreated.Add(users.ResetLifetime)}

func (f *fakeUsers) MakeResetLink(_ context.Context, id uuid.UUID) (users.Reset, string, error) {
	f.id = id
	return testReset, "the-reset-token", f.err
}

func (f *fakeUsers) OpenReset(_ context.Context, token string) (users.Reset, error) {
	f.token = token
	return testReset, f.err
}

func (f *fakeUsers) ResetPassword(_ context.Context, token, password string) (users.Session, error) {
	f.token, f.password = token, password
	return users.Session{User: testReset.User, Token: "new-session-1"}, f.err
}

func TestListUsersAndInvites(t *testing.T) {
	fake := &fakeUsers{users: []users.User{testUser}, invites: []users.Invite{testInvite}}
	h := handler(Stores{Users: fake})

	rec := do(t, h, http.MethodGet, "/api/v1/users", "")
	var people UserList
	if err := json.Unmarshal(rec.Body.Bytes(), &people); rec.Code != http.StatusOK || err != nil || len(people.Items) != 1 ||
		people.Items[0].ID != testUser.ID {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, http.MethodGet, "/api/v1/invites", "")
	var invites InviteList
	if err := json.Unmarshal(rec.Body.Bytes(), &invites); rec.Code != http.StatusOK || err != nil || len(invites.Items) != 1 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if i := invites.Items[0]; i.ID != testInvite.ID || i.Role != Operator || i.InvitedBy != "Ada" ||
		i.CreatedAt.Location() != time.UTC || !i.ExpiresAt.Equal(testInvite.ExpiresAt) {
		t.Errorf("invite = %+v", i)
	}
}

// problemFor sends the request with the store failing with err, and checks the problem it gets back.
func problemFor(t *testing.T, err error, method, path, body string, signedIn bool, wantStatus int, wantFields ...string) Problem {
	t.Helper()
	h := handler(Stores{Users: &fakeUsers{err: err}})
	send := do
	if !signedIn {
		send = doSignedOut
	}
	rec := send(t, h, method, path, body)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s with %v: status %d, want %d (body %s)", method, path, err, rec.Code, wantStatus, rec.Body.String())
	}
	p := decodeProblem(t, rec)
	if got := fieldNames(p); !slices.Equal(got, wantFields) {
		t.Fatalf("%s %s with %v: field errors %v, want %v", method, path, err, got, wantFields)
	}
	return p
}

var invalidRole = &validation.Error{Fields: []validation.FieldError{{Field: "role", Message: "bad"}}}

func TestUpdateUser(t *testing.T) {
	fake := &fakeUsers{}
	id := uuid.New()
	rec := do(t, handler(Stores{Users: fake}), http.MethodPatch, "/api/v1/users/"+id.String(), `{"role":"viewer"}`)
	var got User
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.Role != Viewer {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if fake.id != id || fake.role != users.RoleViewer {
		t.Errorf("store got %v and %q", fake.id, fake.role)
	}

	path := "/api/v1/users/" + id.String()
	problemFor(t, invalidRole, http.MethodPatch, path, `{"role":"viewer"}`, true, http.StatusBadRequest, "role")
	problemFor(t, users.ErrNoUser, http.MethodPatch, path, `{"role":"viewer"}`, true, http.StatusNotFound)
	if p := problemFor(t, users.ErrLastAdmin, http.MethodPatch, path, `{"role":"viewer"}`, true, http.StatusConflict); p.Title != "Velrod needs an admin" {
		t.Errorf("problem = %+v", p)
	}
}

func TestDeleteUser(t *testing.T) {
	fake := &fakeUsers{}
	id := uuid.New()
	if rec := do(t, handler(Stores{Users: fake}), http.MethodDelete, "/api/v1/users/"+id.String(), ""); rec.Code != http.StatusNoContent || fake.id != id {
		t.Fatalf("status %d, store got %v", rec.Code, fake.id)
	}
	problemFor(t, users.ErrNoUser, http.MethodDelete, "/api/v1/users/"+id.String(), "", true, http.StatusNotFound)
	problemFor(t, users.ErrLastAdmin, http.MethodDelete, "/api/v1/users/"+id.String(), "", true, http.StatusConflict)
}

// The signed-in admin makes the invitation, and gets its link's token this once.
func TestCreateInvite(t *testing.T) {
	fake := &fakeUsers{}
	body := `{"email":"bo@example.com","role":"operator"}`
	rec := do(t, handler(Stores{Users: fake}), http.MethodPost, "/api/v1/invites", body)
	var got CreatedInvite
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusCreated || err != nil {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if got.Token != "the-link-token" || got.Invite.ID != testInvite.ID {
		t.Errorf("got %+v", got)
	}
	if want := (users.NewInvite{Email: "bo@example.com", Role: users.RoleOperator}); fake.by != testUser.ID || fake.invited != want {
		t.Errorf("store got %v and %+v, want %v and %+v", fake.by, fake.invited, testUser.ID, want)
	}

	problemFor(t, &validation.Error{Fields: []validation.FieldError{{Field: "email", Message: "bad"}, {Field: "role", Message: "bad"}}},
		http.MethodPost, "/api/v1/invites", body, true, http.StatusBadRequest, "email", "role")
	problemFor(t, users.ErrEmailTaken, http.MethodPost, "/api/v1/invites", body, true, http.StatusConflict, "email")
	if p := problemFor(t, users.ErrNotAdmin, http.MethodPost, "/api/v1/invites", body, true, http.StatusForbidden); p.Detail == nil ||
		*p.Detail != whoMay[users.PermissionAdminister] {
		t.Errorf("problem = %+v", p)
	}
}

func TestWithdrawInvite(t *testing.T) {
	fake := &fakeUsers{}
	id := uuid.New()
	if rec := do(t, handler(Stores{Users: fake}), http.MethodDelete, "/api/v1/invites/"+id.String(), ""); rec.Code != http.StatusNoContent || fake.id != id {
		t.Fatalf("status %d, store got %v", rec.Code, fake.id)
	}
	problemFor(t, users.ErrNoInvite, http.MethodDelete, "/api/v1/invites/"+id.String(), "", true, http.StatusNotFound)
}

// Whoever has a link sees what it's for, signed in or not.
func TestFindInvite(t *testing.T) {
	fake := &fakeUsers{}
	rec := doSignedOut(t, handler(Stores{Users: fake}), http.MethodPost, "/api/v1/invites/find", `{"token":"the-link-token"}`)
	var got Invite
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.Email != "bo@example.com" || fake.token != "the-link-token" {
		t.Fatalf("status %d, body %s, store got %q", rec.Code, rec.Body.String(), fake.token)
	}
	if p := problemFor(t, users.ErrNoInvite, http.MethodPost, "/api/v1/invites/find", `{"token":"x"}`, false, http.StatusNotFound); p.Title != "Invitation ended" {
		t.Errorf("problem = %+v", p)
	}
}

// Accepting an invitation signs the new account in, in place of any session the browser held.
func TestAcceptInvite(t *testing.T) {
	fake, sessions := &fakeUsers{}, newFakeSessions()
	body := `{"token":"the-link-token","name":"Bo","password":"correct horse battery staple"}`
	rec := do(t, handler(Stores{Users: fake, Sessions: sessions}), http.MethodPost, "/api/v1/invites/accept", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if want := (users.Joining{Name: "Bo", Password: "correct horse battery staple"}); fake.token != "the-link-token" || fake.joining != want {
		t.Errorf("store got %q and %+v", fake.token, fake.joining)
	}
	wantSessionCookie(t, rec, "new-session-1")
	if !slices.Contains(sessions.ended, testToken) {
		t.Errorf("ended sessions %v, want the browser's earlier one", sessions.ended)
	}
	var got Session
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.User.Role != Operator || !slices.Equal(got.Permissions, []Permission{Operate, Deploy}) {
		t.Errorf("session = %+v (err %v)", got, err)
	}
	if strings.Contains(rec.Body.String(), "password") {
		t.Errorf("the response mentions the password: %s", rec.Body.String())
	}

	problemFor(t, users.ErrNoInvite, http.MethodPost, "/api/v1/invites/accept", body, false, http.StatusNotFound)
	problemFor(t, &validation.Error{Fields: []validation.FieldError{{Field: "password", Message: "bad"}}},
		http.MethodPost, "/api/v1/invites/accept", body, false, http.StatusBadRequest, "password")
}
