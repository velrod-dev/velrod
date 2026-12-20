package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

type fakeFirstAdmin struct {
	needed  bool
	code    string
	created users.New
	err     error
}

func (f *fakeFirstAdmin) Needed(context.Context) (bool, error) { return f.needed, nil }

func (f *fakeFirstAdmin) Check(_ context.Context, code string) error {
	f.code = code
	return f.err
}

func (f *fakeFirstAdmin) Create(_ context.Context, code string, n users.New) (users.Session, error) {
	f.code, f.created = code, n
	if f.err != nil {
		return users.Session{}, f.err
	}
	created := time.Date(2026, 12, 12, 21, 0, 0, 0, time.FixedZone("EET", 2*60*60)).UTC()
	u := users.User{ID: uuid.New(), Email: n.Email, Name: n.Name, Role: users.RoleAdmin, CreatedAt: created}
	return users.Session{User: u, Token: "new-session-1"}, nil
}

func TestGetFirstAdmin(t *testing.T) {
	for _, needed := range []bool{true, false} {
		rec := doSignedOut(t, handler(Stores{FirstAdmin: &fakeFirstAdmin{needed: needed}}), http.MethodGet, "/api/v1/first-admin", "")
		var got FirstAdminStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.Needed != needed {
			t.Errorf("status %d, body %s, want 200 with needed %v", rec.Code, rec.Body.String(), needed)
		}
	}
}

func TestCheckSetupCode(t *testing.T) {
	for _, c := range []struct {
		name       string
		err        error
		wantStatus int
		wantFields []string
	}{
		{"right", nil, http.StatusNoContent, nil},
		{"wrong", users.ErrWrongSetupCode, http.StatusForbidden, []string{"setupCode"}},
		{"has an admin", users.ErrHasUsers, http.StatusConflict, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			first := &fakeFirstAdmin{err: c.err}
			rec := doSignedOut(t, handler(Stores{FirstAdmin: first}), http.MethodPost, "/api/v1/first-admin/check", `{"setupCode":"CODE"}`)
			if rec.Code != c.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.wantStatus, rec.Body.String())
			}
			if first.code != "CODE" {
				t.Errorf("store got code %q, want CODE", first.code)
			}
			if c.err == nil {
				return
			}
			if got := fieldNames(decodeProblem(t, rec)); strings.Join(got, ",") != strings.Join(c.wantFields, ",") {
				t.Errorf("field errors = %v, want %v", got, c.wantFields)
			}
		})
	}
}

const firstAdminBody = `{"setupCode":"CODE","email":"ada@example.com","name":"Ada","password":"correct horse battery staple"}`

// Creating the first admin signs them in.
func TestCreateFirstAdmin(t *testing.T) {
	first := &fakeFirstAdmin{}
	rec := doSignedOut(t, handler(Stores{FirstAdmin: first}), http.MethodPost, "/api/v1/first-admin", firstAdminBody)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	want := users.New{Email: "ada@example.com", Name: "Ada", Password: "correct horse battery staple"}
	if first.code != "CODE" || first.created != want {
		t.Errorf("store got code %q and %+v, want CODE and %+v", first.code, first.created, want)
	}
	wantSessionCookie(t, rec, "new-session-1")
	var got Session
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if u := got.User; u.Email != "ada@example.com" || u.Role != Admin || u.CreatedAt.Location() != time.UTC {
		t.Errorf("user = %+v", u)
	}
	if strings.Contains(rec.Body.String(), "password") {
		t.Errorf("the response mentions the password: %s", rec.Body.String())
	}
}

func TestCreateFirstAdminErrors(t *testing.T) {
	for _, c := range []struct {
		name       string
		err        error
		wantStatus int
		wantFields []string
	}{
		{"wrong setup code", users.ErrWrongSetupCode, http.StatusForbidden, []string{"setupCode"}},
		{"invalid fields", &validation.Error{Fields: []validation.FieldError{{Field: "email", Message: "bad"}, {Field: "password", Message: "bad"}}},
			http.StatusBadRequest, []string{"email", "password"}},
		{"has an admin", users.ErrHasUsers, http.StatusConflict, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := doSignedOut(t, handler(Stores{FirstAdmin: &fakeFirstAdmin{err: c.err}}), http.MethodPost, "/api/v1/first-admin", firstAdminBody)
			if rec.Code != c.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.wantStatus, rec.Body.String())
			}
			if got := fieldNames(decodeProblem(t, rec)); strings.Join(got, ",") != strings.Join(c.wantFields, ",") {
				t.Fatalf("field errors = %v, want %v", got, c.wantFields)
			}
		})
	}
}
