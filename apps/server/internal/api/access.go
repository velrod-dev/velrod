package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// errNotSignedIn means an operation that needs a session got a request without one.
var errNotSignedIn = errors.New("no one is signed in")

// forbiddenError means the signed-in person's role doesn't give a permission an operation needs.
type forbiddenError struct {
	role  users.Role
	needs users.Permission
}

func (e *forbiddenError) Error() string {
	return fmt.Sprintf("the %s role doesn't give the %s permission", e.role, e.needs)
}

// Which roles give each permission, for telling someone without it whom to ask
var whoMay = map[users.Permission]string{
	users.PermissionOperate:    "Changing clusters and nodes takes the operator or admin role. An admin can give it to you.",
	users.PermissionDeploy:     "Changing projects takes the operator or admin role. An admin can give it to you.",
	users.PermissionAdminister: "Inviting people, and seeing and changing who has an account, takes the admin role.",
}

// forbiddenProblem says what the operation took, and who can give it.
func forbiddenProblem(needs users.Permission) Problem {
	return problem(http.StatusForbidden, "Not allowed", whoMay[needs])
}

// access is what an operation needs, as the contract's security says.
type access struct {
	// public operations need no session
	public bool
	// needs are the permissions the session's role must give, beyond being signed in
	needs []users.Permission
}

// operationAccess is what each operation needs, by operation ID in lowercase, as middleware gets the IDs with their
// first letter capitalized. An operation with no security of its own takes the contract's default, a session.
var operationAccess = sync.OnceValue(func() map[string]access {
	spec, err := GetSwagger()
	if err != nil {
		// The contract is compiled in, so this only fails on a broken build
		panic(err)
	}
	rules := make(map[string]access)
	for _, item := range spec.Paths.Map() {
		for _, op := range item.Operations() {
			var a access
			if op.Security != nil {
				a.public = len(*op.Security) == 0
				// One requirement, the session scheme with its scopes, is all the contract uses
				for _, requirement := range *op.Security {
					for _, scope := range requirement["session"] {
						a.needs = append(a.needs, users.Permission(scope))
					}
				}
			}
			rules[strings.ToLower(op.OperationID)] = a
		}
	}
	return rules
})

// authorize reads the session a request's cookie holds, for the operation, and refuses it as the contract says: an
// operation that needs a session gets none without one, or once it has ended, and one that needs permissions gets
// none from a role that doesn't give them.
func authorize(sessions SessionStore) StrictMiddlewareFunc {
	return func(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
		rule := operationAccess()[strings.ToLower(operationID)]
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			if c, err := r.Cookie(sessionCookie); err == nil {
				u, err := sessions.SessionUser(ctx, c.Value)
				switch {
				case err == nil:
					ctx = context.WithValue(ctx, sessionKey{}, session{user: u, token: c.Value})
					// What the request starts records who asked for it
					ctx = actor.With(ctx, actor.Actor{ID: uuid.NullUUID{UUID: u.ID, Valid: true}, Name: u.Name})
				case !errors.Is(err, users.ErrNoSession):
					return nil, err
				}
			}
			signedIn, ok := sessionFrom(ctx)
			if !ok && !rule.public {
				return nil, errNotSignedIn
			}
			for _, p := range rule.needs {
				if !signedIn.user.Role.Can(p) {
					slog.Info("refused an operation the role doesn't allow", "user", signedIn.user.ID, "operation", operationID, "needs", p)
					return nil, &forbiddenError{role: signedIn.user.Role, needs: p}
				}
			}
			return f(ctx, w, r, request)
		}
	}
}
