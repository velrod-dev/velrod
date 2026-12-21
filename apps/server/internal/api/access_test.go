package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// What anyone signed in may change of their own, with no permission beyond the session: their password, and when they
// last opened a project
var ownAccount = []string{"changepassword", "visitproject"}

// Every operation that changes anything needs a permission, and says it can answer 403, so a new action can't be left
// open to viewers by mistake. Reading clusters, nodes and projects is everyone's, as is changing what's your own.
func TestEveryChangeNeedsAPermission(t *testing.T) {
	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	known := spec.Components.Schemas["Permission"].Value.Enum
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			rule := operationAccess()[strings.ToLower(op.OperationID)]
			if op.Security != nil && len(*op.Security) > 1 {
				t.Errorf("%s has %d security requirements; the middleware reads one", op.OperationID, len(*op.Security))
			}
			for _, p := range rule.needs {
				if !slices.Contains(known, any(string(p))) {
					t.Errorf("%s needs %q, which isn't a Permission", op.OperationID, p)
				}
			}
			if len(rule.needs) > 0 && op.Responses.Status(http.StatusForbidden) == nil {
				t.Errorf("%s needs a permission, but the contract doesn't say it can answer 403", op.OperationID)
			}
			if method != http.MethodGet && !rule.public && !slices.Contains(ownAccount, strings.ToLower(op.OperationID)) && len(rule.needs) != 1 {
				t.Errorf("%s %s changes something, so it needs operate, deploy or administer; it needs %v", method, path, rule.needs)
			}
			if method == http.MethodGet && slices.ContainsFunc(op.Tags, func(tag string) bool {
				return tag == "clusters" || tag == "projects" || tag == "services"
			}) && len(rule.needs) > 0 {
				t.Errorf("%s only reads, which everyone signed in may, but it needs %v", op.OperationID, rule.needs)
			}
			if (slices.Contains(op.Tags, "projects") || slices.Contains(op.Tags, "services")) && len(rule.needs) > 0 &&
				!slices.Equal(rule.needs, []users.Permission{users.PermissionDeploy}) {
				t.Errorf("%s changes projects or their services, so it needs deploy; it needs %v", op.OperationID, rule.needs)
			}
		}
	}
}

// People and invitations are the admins' alone, reading them included, but for the session's own, what an invitation's
// holder needs to join and a reset link's to use it.
func TestOnlyAdminsManagePeople(t *testing.T) {
	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	signedInOrPublic := append([]string{"getfirstadmin", "checksetupcode", "createfirstadmin", "getsession", "signin", "signout", "findinvite", "acceptinvite",
		"findpasswordreset", "resetpassword"}, ownAccount...)
	for _, item := range spec.Paths.Map() {
		for _, op := range item.Operations() {
			if !slices.Contains(op.Tags, "users") || slices.Contains(signedInOrPublic, strings.ToLower(op.OperationID)) {
				continue
			}
			if needs := operationAccess()[strings.ToLower(op.OperationID)].needs; !slices.Equal(needs, []users.Permission{users.PermissionAdminister}) {
				t.Errorf("%s is about people, so it needs administer; it needs %v", op.OperationID, needs)
			}
		}
	}
}

// Each role reaches exactly the operations its permissions allow: the middleware runs every operation in the contract
// for a viewer, an operator and an admin.
func TestEachRoleReachesWhatItMay(t *testing.T) {
	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	middleware := authorize(newFakeSessions())
	for _, who := range []struct {
		token string
		role  users.Role
	}{{viewerToken, users.RoleViewer}, {operatorToken, users.RoleOperator}, {testToken, users.RoleAdmin}} {
		for _, item := range spec.Paths.Map() {
			for _, op := range item.Operations() {
				reached := false
				handler := middleware(func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
					reached = true
					return nil, nil
				}, op.OperationID)
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: who.token})
				_, err := handler(t.Context(), httptest.NewRecorder(), req, nil)

				needs := operationAccess()[strings.ToLower(op.OperationID)].needs
				may := !slices.ContainsFunc(needs, func(p users.Permission) bool { return !who.role.Can(p) })
				forbidden, isForbidden := errors.AsType[*forbiddenError](err)
				switch {
				case may && (!reached || err != nil):
					t.Errorf("a %s was refused %s (%v)", who.role, op.OperationID, err)
				case !may && (reached || !isForbidden || forbidden.role != who.role):
					t.Errorf("a %s reached %s, which needs %v (err %v)", who.role, op.OperationID, needs, err)
				}
			}
		}
	}
}

func TestAViewerIsToldWhoMayChangeClusters(t *testing.T) {
	h := handler(Stores{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/clusters", strings.NewReader(`{}`))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: viewerToken})
	rec := send(h, req, "{}")
	if p := decodeProblem(t, rec); rec.Code != http.StatusForbidden || p.Title != "Not allowed" || p.Detail == nil ||
		!strings.Contains(*p.Detail, "operator or admin role") {
		t.Fatalf("status %d, problem %+v", rec.Code, p)
	}
}

// The session says what its person may do, as the dashboard shows only what they can use.
func TestTheSessionListsItsPermissions(t *testing.T) {
	h := handler(Stores{})
	for _, c := range []struct {
		token string
		want  []Permission
	}{{viewerToken, []Permission{}}, {operatorToken, []Permission{Operate, Deploy}}, {testToken, []Permission{Operate, Deploy, Administer}}} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.token})
		rec := send(h, req, "")
		var got Session
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !slices.Equal(got.Permissions, c.want) {
			t.Errorf("%s: permissions %v (body %s), want %v", c.token, got.Permissions, rec.Body.String(), c.want)
		}
		// An empty list, never null, so clients needn't check for both
		if c.token == viewerToken && !strings.Contains(rec.Body.String(), `"permissions":[]`) {
			t.Errorf("a viewer's permissions are %s", rec.Body.String())
		}
	}
}
