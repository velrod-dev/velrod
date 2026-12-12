package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

type fakeUpgrades struct {
	plan     setup.UpgradePlan
	err      error
	run      setup.UpgradeRun
	startErr error
	mode     setup.UpgradeMode
}

func (f *fakeUpgrades) Plan(context.Context, uuid.UUID) (setup.UpgradePlan, error) {
	return f.plan, f.err
}

func (f *fakeUpgrades) Start(_ context.Context, _ uuid.UUID, mode setup.UpgradeMode) (setup.UpgradeRun, error) {
	f.mode = mode
	return f.run, f.startErr
}

func (f *fakeUpgrades) Latest(context.Context, uuid.UUID) (setup.UpgradeRun, error) {
	return f.run, f.startErr
}

func (f *fakeUpgrades) StartRollback(_ context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	return rollback.Rollback{ID: uuid.New(), ClusterID: clusterID, Step: rollback.StepUpgrade, Status: rollback.Queued, CreatedAt: time.Now()}, f.startErr
}

func TestGetUpgradePlan(t *testing.T) {
	cp := uuid.New()
	upgrades := &fakeUpgrades{plan: setup.UpgradePlan{Release: "1.37.3", Target: "1.37.4",
		Nodes:    []setup.UpgradeNode{{ID: cp, Name: "cp-1", Role: nodes.RoleControlPlane, Kubelet: "1.37.3"}, {ID: uuid.New(), Name: "worker-1", Role: nodes.RoleWorker}},
		Warnings: []setup.UpgradeWarning{{Message: "Both."}, {Mode: setup.UpgradeOneAtATime, Message: "One at a time."}}}}
	rec := do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrade-plan", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	// Releases as the API writes them; an empty list rather than null; a warning for both modes names none
	for _, want := range []string{`"release":"v1.37.3"`, `"target":"v1.37.4"`, `"problems":[]`, `"kubelet":"v1.37.3"`, `{"message":"Both."}`,
		`{"message":"One at a time.","mode":"one-at-a-time"}`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %s: %s", want, rec.Body.String())
		}
	}
	var p UpgradePlan
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Nodes[1].Kubelet != nil || p.Nodes[0].ID != cp {
		t.Errorf("plan = %+v, %v", p, err)
	}

	// Up to date, and unknown
	upgrades.plan = setup.UpgradePlan{Release: "1.37.4"}
	rec = do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrade-plan", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "target") || !strings.Contains(rec.Body.String(), `"nodes":[]`) {
		t.Errorf("up to date: %d %s", rec.Code, rec.Body.String())
	}
	upgrades.err = setup.ErrClusterNotFound
	rec = do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrade-plan", "")
	if rec.Code != http.StatusNotFound || decodeProblem(t, rec).Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %s", rec.Code, rec.Body.String())
	}
}

func TestStartUpgrade(t *testing.T) {
	run := setup.UpgradeRun{Run: setup.Run{ID: uuid.New(), Status: setup.RunQueued, CreatedAt: time.Now(),
		Nodes: []setup.NodeStages{{NodeID: uuid.New(), Stages: []setup.Stage{{ID: setup.StageBackup, Title: "Backup", Status: setup.StagePending}}}}},
		From: "1.37.3", To: "1.37.4", Mode: setup.UpgradeAllAtOnce}
	upgrades := &fakeUpgrades{run: run}
	path := "/api/v1/clusters/" + uuid.NewString() + "/upgrades"
	rec := do(t, handler(Stores{Upgrades: upgrades}), http.MethodPost, path, `{"mode":"all-at-once"}`)
	if rec.Code != http.StatusAccepted || upgrades.mode != setup.UpgradeAllAtOnce {
		t.Fatalf("status = %d, mode %q (body %s)", rec.Code, upgrades.mode, rec.Body.String())
	}
	for _, want := range []string{`"fromRelease":"v1.37.3"`, `"toRelease":"v1.37.4"`, `"mode":"all-at-once"`, `"stage":"backup"`, `"status":"queued"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %s: %s", want, rec.Body.String())
		}
	}
	rec = do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrades/latest", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"toRelease":"v1.37.4"`) {
		t.Errorf("latest: %d %s", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		name, body string
		err        error
		status     int
		title      string
	}{
		{"an unknown mode", `{"mode":"sideways"}`, nil, http.StatusBadRequest, "Invalid upgrade"},
		{"problems in the way", `{"mode":"one-at-a-time"}`, &setup.UpgradeBlockedError{Problems: []string{"worker-1 isn't Ready."}}, http.StatusConflict, "Can't upgrade yet"},
		{"up to date", `{"mode":"one-at-a-time"}`, setup.ErrUpToDate, http.StatusConflict, "Up to date"},
		{"a worker added since it stopped", `{"mode":"one-at-a-time"}`, &setup.AddedSinceError{Nodes: []string{"worker-3"}}, http.StatusConflict, "Added since"},
		{"an upgrade under way", `{"mode":"one-at-a-time"}`, scope.ErrUpgrading, http.StatusConflict, "Upgrading"},
		{"an unknown cluster", `{"mode":"one-at-a-time"}`, setup.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
	} {
		upgrades := &fakeUpgrades{startErr: tc.err}
		rec := do(t, handler(Stores{Upgrades: upgrades}), http.MethodPost, path, tc.body)
		if p := decodeProblem(t, rec); rec.Code != tc.status || p.Title != tc.title {
			t.Errorf("%s: %d %+v", tc.name, rec.Code, p)
		}
	}
	rec = do(t, handler(Stores{Upgrades: &fakeUpgrades{startErr: setup.ErrNoRun}}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrades/latest", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("latest of a cluster never upgraded: %d", rec.Code)
	}
}

func TestStartUpgradeRollback(t *testing.T) {
	path := "/api/v1/clusters/" + uuid.NewString() + "/upgrades/rollback"
	rec := do(t, handler(Stores{Upgrades: &fakeUpgrades{}}), http.MethodPost, path, "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"step":"upgrade"`) {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		err    error
		status int
		title  string
	}{
		{setup.ErrNoRun, http.StatusConflict, "Not upgraded"},
		{setup.ErrBackupGone, http.StatusConflict, "Backup gone"},
		{&setup.AddedSinceError{Nodes: []string{"worker-3"}}, http.StatusConflict, "Added since"},
		{scope.ErrRollingBack, http.StatusConflict, "Already rolling back"},
		{scope.ErrUpgrading, http.StatusConflict, "Upgrading"},
		{setup.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
	} {
		rec := do(t, handler(Stores{Upgrades: &fakeUpgrades{startErr: tc.err}}), http.MethodPost, path, "")
		if p := decodeProblem(t, rec); rec.Code != tc.status || p.Title != tc.title {
			t.Errorf("%v: %d %+v", tc.err, rec.Code, p)
		}
	}
	rec = do(t, handler(Stores{Upgrades: &fakeUpgrades{startErr: &setup.AddedSinceError{Nodes: []string{"worker-3"}}}}), http.MethodPost, path, "")
	if p := decodeProblem(t, rec); p.Detail == nil || !strings.Contains(*p.Detail, "Remove it first.") {
		t.Errorf("added since: %+v", p)
	}
}
