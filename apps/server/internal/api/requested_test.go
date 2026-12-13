package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// What a request starts is for whoever is signed in, and for no one on a public operation without a session.
func TestARequestActsForWhoIsSignedIn(t *testing.T) {
	for _, c := range []struct {
		operation, token string
		want             actor.Actor
	}{
		{"StartPrecheck", testToken, actor.Actor{ID: uuid.NullUUID{UUID: testUser.ID, Valid: true}, Name: testUser.Name}},
		{"SignIn", "", actor.Actor{}},
	} {
		var got actor.Actor
		h := authorize(newFakeSessions())(func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ any) (any, error) {
			got = actor.From(ctx)
			return nil, nil
		}, c.operation)
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		if c.token != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.token})
		}
		if _, err := h(t.Context(), httptest.NewRecorder(), req, nil); err != nil || got != c.want {
			t.Errorf("%s acts for %+v (err %v), want %+v", c.operation, got, err, c.want)
		}
	}
}

// Every kind of run says who asked for it, and leaves it out for one from before Velrod recorded it.
func TestRunsSayWhoAskedForThem(t *testing.T) {
	ada := actor.Actor{ID: uuid.NullUUID{UUID: uuid.New(), Valid: true}, Name: "Ada"}
	for _, by := range []actor.Actor{ada, {}} {
		got := map[string]*string{
			"checks":   toAPIRun(precheck.Run{RequestedBy: by}).RequestedBy,
			"setup":    toAPISetup(setup.Run{RequestedBy: by}).RequestedBy,
			"upgrade":  toAPIUpgrade(setup.UpgradeRun{Run: setup.Run{RequestedBy: by}}).RequestedBy,
			"rollback": toAPIRollback(rollback.Rollback{RequestedBy: by}).RequestedBy,
		}
		for kind, name := range got {
			if (by.Name == "") != (name == nil) || (name != nil && *name != by.Name) {
				t.Errorf("a %s requested by %q says %v", kind, by.Name, name)
			}
		}
	}
}
