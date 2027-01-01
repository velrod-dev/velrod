package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

// fakeOperator acts on testService, recording each action, or fails with err.
type fakeOperator struct {
	err  error
	done []string
}

func (f *fakeOperator) act(what string, id uuid.UUID) (services.Service, error) {
	if f.err != nil {
		return services.Service{}, f.err
	}
	if id != testService.ID {
		return services.Service{}, services.ErrNotFound
	}
	f.done = append(f.done, what)
	svc := testService
	svc.Stopped = what == "stop"
	return svc, nil
}

func (f *fakeOperator) Restart(_ context.Context, id uuid.UUID) (services.Service, error) {
	return f.act("restart", id)
}
func (f *fakeOperator) Stop(_ context.Context, id uuid.UUID) (services.Service, error) {
	return f.act("stop", id)
}
func (f *fakeOperator) Start(_ context.Context, id uuid.UUID) (services.Service, error) {
	return f.act("start", id)
}
func (f *fakeOperator) RevokeOldKeys(_ context.Context, id uuid.UUID) (services.Service, error) {
	return f.act("revoke", id)
}

func TestOperateServices(t *testing.T) {
	op := &fakeOperator{}
	h := handler(Stores{Operator: op})
	path := "/api/v1/services/" + testService.ID.String()

	for action, code := range map[string]int{"restart": http.StatusAccepted, "stop": http.StatusOK, "start": http.StatusOK} {
		rec := do(t, h, http.MethodPost, path+"/"+action, "")
		var svc Service
		if err := json.Unmarshal(rec.Body.Bytes(), &svc); rec.Code != code || err != nil || svc.Stopped != (action == "stop") {
			t.Errorf("%s: status %d, body %s", action, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/services/"+uuid.NewString()+"/stop", ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown service: status %d", rec.Code)
	}
	for err, want := range map[error]int{
		services.ErrDeploying:   http.StatusConflict,
		services.ErrNotDeployed: http.StatusConflict,
		services.ErrStopped:     http.StatusConflict,
		services.ErrDeleting:    http.StatusConflict,
		&services.ClusterError{Reason: "Velrod couldn't log in to cp-1."}: http.StatusUnprocessableEntity,
	} {
		op.err = err
		rec := do(t, h, http.MethodPost, path+"/restart", "")
		if p := decodeProblem(t, rec); rec.Code != want || p.Detail == nil || *p.Detail == "" {
			t.Errorf("%v: status %d, body %s", err, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, h, http.MethodPost, path+"/restart", ""); rec.Code == http.StatusAccepted {
		t.Error("restarted while it can't")
	}
}

func TestCancelRelease(t *testing.T) {
	store := &fakeServices{list: []services.Service{testService}, releases: []services.Release{testRelease}}
	h := handler(Stores{Services: store})
	path := "/api/v1/releases/" + testRelease.ID.String() + "/cancel"

	if rec := do(t, h, http.MethodPost, path, ""); rec.Code != http.StatusAccepted || store.cancelled != testRelease.ID {
		t.Errorf("cancel: status %d, cancelled %v", rec.Code, store.cancelled)
	}
	store.err = services.ErrReleaseDone
	if rec := do(t, h, http.MethodPost, path, ""); rec.Code != http.StatusConflict {
		t.Errorf("cancel one that's over: status %d", rec.Code)
	}
	store.err = services.ErrReleaseNotFound
	if rec := do(t, h, http.MethodPost, path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("cancel an unknown one: status %d", rec.Code)
	}
}

func TestListServiceEvents(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	store := &fakeServices{list: []services.Service{testService}, events: []services.Event{
		{ID: uuid.New(), At: at, Kind: services.EventRestarted, Message: "Restarted its replicas.", Release: 2,
			Actor: actor.Actor{Name: "Ada"}},
		{ID: uuid.New(), At: at.Add(-time.Minute), Kind: services.EventReplicaCrashed, Message: "api-a stopped with exit code 1 and was started again."},
	}}
	h := handler(Stores{Services: store})
	rec := do(t, h, http.MethodGet, "/api/v1/services/"+testService.ID.String()+"/events", "")
	var list ServiceEventList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusOK || err != nil || len(list.Items) != 2 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if e := list.Items[0]; e.Kind != Restarted || e.Actor == nil || *e.Actor != "Ada" || e.Release == nil || *e.Release != 2 {
		t.Errorf("first %+v", e)
	}
	// What the cluster did is no one's
	if e := list.Items[1]; e.Actor != nil || e.Release != nil {
		t.Errorf("second %+v", e)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/services/"+uuid.NewString()+"/events", ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown service: status %d", rec.Code)
	}
}

func TestDeleteHistory(t *testing.T) {
	store := &fakeServices{list: []services.Service{testService}}
	h := handler(Stores{Services: store})
	id := uuid.New()
	service, release := "/api/v1/services/"+testServiceID.String()+"/events", "/api/v1/releases/"+id.String()

	for _, path := range []string{service + "/" + id.String(), release} {
		store.deleted = uuid.Nil
		if rec := do(t, h, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent || store.deleted != id {
			t.Errorf("%s: status %d, deleted %v", path, rec.Code, store.deleted)
		}
	}
	if rec := do(t, h, http.MethodDelete, service, ""); rec.Code != http.StatusNoContent {
		t.Errorf("clearing the events: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodDelete, "/api/v1/services/"+uuid.NewString()+"/events", ""); rec.Code != http.StatusNotFound {
		t.Errorf("clearing an unknown service's: status %d", rec.Code)
	}
	store.err = services.ErrEventNotFound
	if rec := do(t, h, http.MethodDelete, service+"/"+id.String(), ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown event: status %d", rec.Code)
	}
	store.err = services.ErrReleaseNotFound
	if rec := do(t, h, http.MethodDelete, release, ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown release: status %d", rec.Code)
	}
	store.err = &services.KeptError{Reason: "v2 is live."}
	if rec := do(t, h, http.MethodDelete, release, ""); rec.Code != http.StatusConflict || *decodeProblem(t, rec).Detail != "v2 is live." {
		t.Errorf("one that stays: status %d, body %s", rec.Code, rec.Body.String())
	}
}
