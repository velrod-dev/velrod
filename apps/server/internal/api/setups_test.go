package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/deletion"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

type fakeSetups struct {
	startErr error
	latest   *setup.Run
	status   setup.RunStatus
	lines    []runlog.Line
}

func (f *fakeSetups) StartRollback(_ context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	if f.startErr != nil {
		return rollback.Rollback{}, f.startErr
	}
	return rollback.Rollback{ID: uuid.New(), ClusterID: clusterID, Step: rollback.StepSetup, Status: rollback.Queued, CreatedAt: time.Now()}, nil
}

// fakeRollbacks holds one rollback, with its status and log.
type fakeRollbacks struct {
	latest *rollback.Rollback
	status rollback.Status
	lines  []runlog.Line
	// goneAfter is how many times it answers with status before the rollback goes, with its cluster; 0 for never
	goneAfter, asked int
	// nodes are the nodes that exist, for LatestNode
	nodes []uuid.UUID
}

func (f *fakeRollbacks) Latest(_ context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	if f.latest == nil || f.latest.ClusterID != clusterID {
		return rollback.Rollback{}, rollback.ErrNone
	}
	return *f.latest, nil
}

func (f *fakeRollbacks) LatestNode(_ context.Context, nodeID uuid.UUID) (rollback.Rollback, error) {
	switch {
	case !slices.Contains(f.nodes, nodeID):
		return rollback.Rollback{}, rollback.ErrNodeNotFound
	case f.latest == nil || f.latest.NodeID == nil || *f.latest.NodeID != nodeID:
		return rollback.Rollback{}, rollback.ErrNone
	}
	return *f.latest, nil
}

func (f *fakeRollbacks) Status(context.Context, uuid.UUID) (rollback.Status, error) {
	f.asked++
	if f.status == "" || f.goneAfter > 0 && f.asked > f.goneAfter {
		return "", rollback.ErrNotFound
	}
	return f.status, nil
}

func (f *fakeRollbacks) Logs(_ context.Context, _ uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	var out []runlog.Line
	for _, l := range f.lines {
		if l.ID > after && len(out) < limit {
			out = append(out, l)
		}
	}
	return out, nil
}

func (f *fakeSetups) Start(_ context.Context, clusterID uuid.UUID) (setup.Run, error) {
	if f.startErr != nil {
		return setup.Run{}, f.startErr
	}
	return setup.Run{ID: uuid.New(), ClusterID: clusterID, Status: setup.RunQueued, CreatedAt: time.Now()}, nil
}

func (f *fakeSetups) StartNodeRollback(_ context.Context, nodeID uuid.UUID) (rollback.Rollback, error) {
	if f.startErr != nil {
		return rollback.Rollback{}, f.startErr
	}
	return rollback.Rollback{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &nodeID, Step: rollback.StepSetup, Status: rollback.Queued, CreatedAt: time.Now()}, nil
}

func (f *fakeSetups) StartNode(_ context.Context, nodeID uuid.UUID) (setup.Run, error) {
	if f.startErr != nil {
		return setup.Run{}, f.startErr
	}
	return setup.Run{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &nodeID, Status: setup.RunQueued, CreatedAt: time.Now()}, nil
}

func (f *fakeSetups) LatestNode(_ context.Context, nodeID uuid.UUID) (setup.Run, error) {
	switch {
	case f.latest != nil && f.latest.NodeID != nil && *f.latest.NodeID == nodeID:
		return *f.latest, nil
	case f.latest != nil && f.latest.ClusterID == nodeID:
		// The test names a node that exists, but was never set up on its own, by its cluster's ID
		return setup.Run{}, setup.ErrNoRun
	}
	return setup.Run{}, setup.ErrNodeNotFound
}

func (f *fakeSetups) Latest(_ context.Context, clusterID uuid.UUID) (setup.Run, error) {
	if f.latest == nil || f.latest.ClusterID != clusterID {
		return setup.Run{}, setup.ErrNoRun
	}
	return *f.latest, nil
}

func (f *fakeSetups) Status(context.Context, uuid.UUID) (setup.RunStatus, error) {
	if f.status == "" {
		return "", setup.ErrRunNotFound
	}
	return f.status, nil
}

func (f *fakeSetups) Logs(_ context.Context, _ uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	var out []runlog.Line
	for _, l := range f.lines {
		if l.ID > after && len(out) < limit {
			out = append(out, l)
		}
	}
	return out, nil
}

func TestStartSetup(t *testing.T) {
	clusterID := uuid.New()
	tests := []struct {
		err        error
		wantStatus int
		wantTitle  string
	}{
		{nil, http.StatusAccepted, ""},
		{setup.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
		{scope.ErrSettingUp, http.StatusConflict, "Already setting up"},
		{setup.ErrSetUp, http.StatusConflict, "Already set up"},
		{scope.ErrConnected, http.StatusConflict, "Connected"},
		{scope.ErrChecking, http.StatusConflict, "Checking"},
		{setup.ErrNotChecked, http.StatusConflict, "Not checked"},
		{setup.ErrChecksFailed, http.StatusConflict, "Checks failed"},
		{scope.ErrRollingBack, http.StatusConflict, "Rolling back"},
	}
	for _, tt := range tests {
		rec := do(t, handler(Stores{Setups: &fakeSetups{startErr: tt.err}}), http.MethodPost, "/api/v1/clusters/"+clusterID.String()+"/setups", "")
		if rec.Code != tt.wantStatus {
			t.Errorf("%v: status = %d, want %d", tt.err, rec.Code, tt.wantStatus)
			continue
		}
		if tt.wantTitle != "" {
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%v: title = %q, want %q", tt.err, p.Title, tt.wantTitle)
			}
			continue
		}
		var run SetupRun
		if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil || run.ClusterID != clusterID || run.Status != SetupRunStatusQueued {
			t.Errorf("run = %+v, %v", run, err)
		}
	}
}

func TestStartNodeSetup(t *testing.T) {
	nodeID := uuid.New()
	for _, tt := range []struct {
		err        error
		wantStatus int
		wantTitle  string
	}{
		{nil, http.StatusAccepted, ""},
		{setup.ErrNodeNotFound, http.StatusNotFound, "Node not found"},
		{scope.ErrSettingUp, http.StatusConflict, "Already setting up"},
		{scope.ErrChecking, http.StatusConflict, "Checking"},
		{scope.ErrRollingBack, http.StatusConflict, "Rolling back"},
		{setup.ErrClusterNotSetUp, http.StatusConflict, "Cluster not set up"},
		{setup.ErrNodeSetUp, http.StatusConflict, "Already set up"},
		{scope.ErrConnected, http.StatusConflict, "Connected"},
		{setup.ErrNotChecked, http.StatusConflict, "Not checked"},
		{setup.ErrChecksFailed, http.StatusConflict, "Checks failed"},
	} {
		rec := do(t, handler(Stores{Setups: &fakeSetups{startErr: tt.err}}), http.MethodPost, "/api/v1/nodes/"+nodeID.String()+"/setups", "")
		if rec.Code != tt.wantStatus {
			t.Errorf("%v: status = %d, want %d", tt.err, rec.Code, tt.wantStatus)
			continue
		}
		if tt.wantTitle != "" {
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%v: title = %q, want %q", tt.err, p.Title, tt.wantTitle)
			}
			continue
		}
		var run SetupRun
		if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil || run.NodeID == nil || *run.NodeID != nodeID || run.Status != SetupRunStatusQueued {
			t.Errorf("run = %+v, %v", run, err)
		}
	}
}

func TestStartNodeSetupRollback(t *testing.T) {
	nodeID := uuid.New()
	for _, tt := range []struct {
		err        error
		wantStatus int
		wantTitle  string
	}{
		{nil, http.StatusAccepted, ""},
		{setup.ErrNodeNotFound, http.StatusNotFound, "Node not found"},
		{setup.ErrNoRun, http.StatusConflict, "Not set up"},
		{scope.ErrSettingUp, http.StatusConflict, "Setting up"},
		{scope.ErrChecking, http.StatusConflict, "Checking"},
		{scope.ErrRollingBack, http.StatusConflict, "Already rolling back"},
	} {
		rec := do(t, handler(Stores{Setups: &fakeSetups{startErr: tt.err}}), http.MethodPost, "/api/v1/nodes/"+nodeID.String()+"/setups/rollback", "")
		if rec.Code != tt.wantStatus {
			t.Errorf("%v: status = %d, want %d", tt.err, rec.Code, tt.wantStatus)
			continue
		}
		if tt.wantTitle != "" {
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%v: title = %q, want %q", tt.err, p.Title, tt.wantTitle)
			}
			continue
		}
		var r Rollback
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || r.NodeID == nil || *r.NodeID != nodeID || r.Step != RollbackStepSetup || r.UndoFixes != nil {
			t.Errorf("rollback = %+v, %v", r, err)
		}
	}
}

func TestGetLatestNodeSetup(t *testing.T) {
	nodeID, unset := uuid.New(), uuid.New()
	run := setup.Run{ID: uuid.New(), ClusterID: unset, NodeID: &nodeID, Status: setup.RunDone, CreatedAt: time.Now(),
		Nodes: []setup.NodeStages{{NodeID: nodeID, Stages: []setup.Stage{{ID: setup.StageJoin, Title: "Join", Status: setup.StageDone}}}}}
	h := handler(Stores{Setups: &fakeSetups{latest: &run}})
	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+nodeID.String()+"/setups/latest", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nodeId":"`+nodeID.String()+`"`) {
		t.Errorf("status %d: %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+unset.String()+"/setups/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not set up" {
		t.Errorf("node never set up on its own: %d %+v", rec.Code, p)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+uuid.NewString()+"/setups/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Node not found" {
		t.Errorf("unknown node: %d %+v", rec.Code, p)
	}
}

func TestGetLatestSetup(t *testing.T) {
	clusterID, nodeID := uuid.New(), uuid.New()
	started := time.Date(2026, 12, 4, 1, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60)).UTC()
	run := setup.Run{ID: uuid.New(), ClusterID: clusterID, Status: setup.RunFailed, Error: "Setup failed on w.", CreatedAt: started, StartedAt: started,
		FinishedAt: started.Add(time.Second),
		Nodes: []setup.NodeStages{{NodeID: nodeID, Stages: []setup.Stage{{
			ID: setup.StagePackages, Title: "Packages", Status: setup.StageFailed, Error: "Apt failed.", StartedAt: started,
			Changes: []setup.Change{{Kind: setup.ChangePackage, Name: "cri-o", Value: "1.37.0-1.1", Previous: "1.36.2-1.1"}},
		}}}},
	}
	store := &fakeClusters{list: []clusters.Cluster{{ID: clusterID}, {ID: uuid.New()}}}
	h := handler(Stores{Clusters: store, Setups: &fakeSetups{latest: &run}})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+clusterID.String()+"/setups/latest", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	// Changes say what they did, and times are in UTC; a stage not finished has no finish time
	body := rec.Body.String()
	for _, want := range []string{`"error":"Setup failed on w."`, `"startedAt":"2026-12-03T22:00:00Z"`,
		`"stages":[{"changes":[{"kind":"package","summary":"Upgraded cri-o to 1.37.0-1.1, from 1.36.2-1.1."}],"error":"Apt failed.","stage":"packages","startedAt":"2026-12-03T22:00:00Z","status":"failed","title":"Packages"}]`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s:\n%s", want, body)
		}
	}

	// A cluster never set up, and one that doesn't exist, are told apart
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+store.list[1].ID.String()+"/setups/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not set up yet" {
		t.Errorf("cluster not set up: %d %+v", rec.Code, p)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/setups/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %+v", rec.Code, p)
	}
}

func TestStreamSetupLogs(t *testing.T) {
	nodeID := uuid.New()
	at := time.Date(2026, 12, 4, 1, 2, 3, 0, time.UTC)
	store := &fakeSetups{status: setup.RunDone, lines: []runlog.Line{
		{ID: 1, Time: at, Level: runlog.Info, Message: "Setting up cp."},
		{ID: 2, NodeID: nodeID, Time: at, Level: runlog.Success, Message: "Packages: ready, with nothing to change."},
	}}
	srv := httptest.NewServer(handler(Stores{Setups: store}))
	defer srv.Close()

	resp, err := getSignedIn(srv.URL + "/api/v1/setups/" + uuid.NewString() + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, headers %v", resp.StatusCode, resp.Header)
	}
	var got []string
	for _, e := range readEvents(t, resp.Body) {
		got = append(got, e.id+" "+e.name+" "+e.data)
	}
	want := []string{
		`1 log {"id":1,"level":"info","message":"Setting up cp.","time":"2026-12-04T01:02:03Z"}`,
		`2 log {"id":2,"level":"success","message":"Packages: ready, with nothing to change.","nodeId":"` + nodeID.String() + `","time":"2026-12-04T01:02:03Z"}`,
		` status {"status":"done"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	rec := do(t, handler(Stores{Setups: &fakeSetups{}}), http.MethodGet, "/api/v1/setups/"+uuid.NewString()+"/logs", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Setup not found" {
		t.Errorf("unknown setup: %d %+v", rec.Code, p)
	}
}

func TestStartSetupRollback(t *testing.T) {
	clusterID := uuid.New()
	tests := []struct {
		err        error
		wantStatus int
		wantTitle  string
	}{
		{nil, http.StatusAccepted, ""},
		{setup.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
		{setup.ErrNoRun, http.StatusConflict, "Not set up"},
		{scope.ErrSettingUp, http.StatusConflict, "Setting up"},
		{scope.ErrChecking, http.StatusConflict, "Checking"},
		{scope.ErrRollingBack, http.StatusConflict, "Already rolling back"},
	}
	for _, tt := range tests {
		rec := do(t, handler(Stores{Setups: &fakeSetups{startErr: tt.err}}), http.MethodPost, "/api/v1/clusters/"+clusterID.String()+"/setups/rollback", "")
		if rec.Code != tt.wantStatus {
			t.Errorf("%v: status = %d, want %d", tt.err, rec.Code, tt.wantStatus)
			continue
		}
		if tt.wantTitle != "" {
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%v: title = %q, want %q", tt.err, p.Title, tt.wantTitle)
			}
			continue
		}
		var rollback Rollback
		if err := json.Unmarshal(rec.Body.Bytes(), &rollback); err != nil || rollback.ClusterID != clusterID || rollback.Step != RollbackStepSetup ||
			rollback.Status != SetupRunStatusQueued {
			t.Errorf("rollback = %+v, %v", rollback, err)
		}
	}
}

type fakeDeletions struct {
	err      error
	rollBack bool
}

func (f *fakeDeletions) Delete(_ context.Context, clusterID uuid.UUID, rollBack bool) (*rollback.Rollback, error) {
	f.rollBack = rollBack
	if f.err != nil || !rollBack {
		return nil, f.err
	}
	return &rollback.Rollback{ID: uuid.New(), ClusterID: clusterID, Step: rollback.StepSetup, ThenDelete: true, Status: rollback.Queued}, nil
}

func (f *fakeDeletions) DeleteNode(_ context.Context, nodeID uuid.UUID, rollBack bool) (*rollback.Rollback, error) {
	f.rollBack = rollBack
	if f.err != nil || !rollBack {
		return nil, f.err
	}
	return &rollback.Rollback{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &nodeID, Step: rollback.StepSetup, ThenDelete: true, Status: rollback.Queued}, nil
}

func TestDeleteNode(t *testing.T) {
	nodeID := uuid.New()
	for _, tt := range []struct {
		query      string
		err        error
		rollBack   bool
		wantStatus int
		wantTitle  string
	}{
		{"", nil, false, http.StatusNoContent, ""},
		{"?rollBack=true", nil, true, http.StatusAccepted, ""},
		{"", deletion.ErrNodeNotFound, false, http.StatusNotFound, "Node not found"},
		{"?rollBack=true", deletion.ErrControlPlane, true, http.StatusConflict, "Control plane"},
		{"?rollBack=true", scope.ErrChecking, true, http.StatusConflict, "Checking"},
		{"?rollBack=true", scope.ErrSettingUp, true, http.StatusConflict, "Setting up"},
		{"", scope.ErrRollingBack, false, http.StatusConflict, "Rolling back"},
	} {
		store := &fakeDeletions{err: tt.err}
		rec := do(t, handler(Stores{Deletions: store}), http.MethodDelete, "/api/v1/nodes/"+nodeID.String()+tt.query, "")
		if rec.Code != tt.wantStatus || store.rollBack != tt.rollBack {
			t.Errorf("%q, %v: status = %d, rollBack %v; want %d, %v", tt.query, tt.err, rec.Code, store.rollBack, tt.wantStatus, tt.rollBack)
			continue
		}
		switch {
		case tt.wantTitle != "":
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%v: title = %q, want %q", tt.err, p.Title, tt.wantTitle)
			}
		case rec.Code == http.StatusAccepted:
			var r Rollback
			if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || r.NodeID == nil || *r.NodeID != nodeID || !r.ThenDelete {
				t.Errorf("rollback = %+v, %v", r, err)
			}
		}
	}
}

func TestDeleteCluster(t *testing.T) {
	clusterID := uuid.New()
	tests := []struct {
		query      string
		err        error
		rollBack   bool
		wantStatus int
		wantTitle  string
	}{
		{"", nil, false, http.StatusNoContent, ""},
		{"?rollBack=false", nil, false, http.StatusNoContent, ""},
		{"?rollBack=true", nil, true, http.StatusAccepted, ""},
		{"", deletion.ErrClusterNotFound, false, http.StatusNotFound, "Cluster not found"},
		{"?rollBack=true", scope.ErrChecking, true, http.StatusConflict, "Checking"},
		{"?rollBack=true", scope.ErrSettingUp, true, http.StatusConflict, "Setting up"},
		{"", scope.ErrRollingBack, false, http.StatusConflict, "Rolling back"},
	}
	for _, tt := range tests {
		store := &fakeDeletions{err: tt.err}
		rec := do(t, handler(Stores{Deletions: store}), http.MethodDelete, "/api/v1/clusters/"+clusterID.String()+tt.query, "")
		if rec.Code != tt.wantStatus || store.rollBack != tt.rollBack {
			t.Errorf("%q, %v: status = %d, rollBack %v; want %d, %v", tt.query, tt.err, rec.Code, store.rollBack, tt.wantStatus, tt.rollBack)
			continue
		}
		switch {
		case tt.wantTitle != "":
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%v: title = %q, want %q", tt.err, p.Title, tt.wantTitle)
			}
		case rec.Code == http.StatusAccepted:
			var r Rollback
			if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || r.ClusterID != clusterID || !r.ThenDelete || r.Step != RollbackStepSetup {
				t.Errorf("rollback = %+v, %v", r, err)
			}
		case rec.Body.Len() != 0:
			t.Errorf("a 204 with a body: %q", rec.Body.String())
		}
	}
	if rec := do(t, handler(Stores{Deletions: &fakeDeletions{}}), http.MethodDelete, "/api/v1/clusters/"+clusterID.String()+"?rollBack=maybe", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("rollBack=maybe: status = %d", rec.Code)
	}
}

func TestGetLatestRollback(t *testing.T) {
	clusterID := uuid.New()
	started := time.Date(2026, 12, 5, 1, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60)).UTC()
	// A rollback of the checks says whether it undoes their fixes; one of setup doesn't
	r := rollback.Rollback{ID: uuid.New(), ClusterID: clusterID, Step: rollback.StepChecks, UndoFixes: true, Status: rollback.Failed,
		Error: "Rollback failed on w.", CreatedAt: started, StartedAt: started}
	store := &fakeClusters{list: []clusters.Cluster{{ID: clusterID}, {ID: uuid.New()}}}
	h := handler(Stores{Clusters: store, Rollbacks: &fakeRollbacks{latest: &r}})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+clusterID.String()+"/rollbacks/latest", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	for _, want := range []string{`"error":"Rollback failed on w."`, `"step":"checks"`, `"undoFixes":true`, `"status":"failed"`, `"startedAt":"2026-12-04T22:00:00Z"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %s:\n%s", want, rec.Body)
		}
	}
	if strings.Contains(rec.Body.String(), "finishedAt") || strings.Contains(rec.Body.String(), "nodeId") {
		t.Errorf("an unfinished rollback of the whole cluster has a finish time or a node: %s", rec.Body)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+store.list[1].ID.String()+"/rollbacks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not rolled back" {
		t.Errorf("cluster never rolled back: %d %+v", rec.Code, p)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/rollbacks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %+v", rec.Code, p)
	}
}

func TestGetLatestNodeRollback(t *testing.T) {
	rolledBack, never := uuid.New(), uuid.New()
	r := rollback.Rollback{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &rolledBack, Step: rollback.StepChecks, UndoFixes: true, Status: rollback.Done,
		CreatedAt: time.Now(), StartedAt: time.Now(), FinishedAt: time.Now()}
	h := handler(Stores{Rollbacks: &fakeRollbacks{latest: &r, nodes: []uuid.UUID{rolledBack, never}}})

	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+rolledBack.String()+"/rollbacks/latest", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nodeId":"`+rolledBack.String()+`"`) {
		t.Errorf("status %d: %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+never.String()+"/rollbacks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not rolled back" {
		t.Errorf("node never rolled back: %d %+v", rec.Code, p)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+uuid.NewString()+"/rollbacks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Node not found" {
		t.Errorf("unknown node: %d %+v", rec.Code, p)
	}
}

func TestStreamRollbackLogs(t *testing.T) {
	at := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	store := &fakeRollbacks{status: rollback.Done, lines: []runlog.Line{{ID: 1, Time: at, Level: runlog.Info, Message: "Rolling setup back on cp."}}}
	srv := httptest.NewServer(handler(Stores{Rollbacks: store}))
	defer srv.Close()
	resp, err := getSignedIn(srv.URL + "/api/v1/rollbacks/" + uuid.NewString() + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got []string
	for _, e := range readEvents(t, resp.Body) {
		got = append(got, e.name+" "+e.data)
	}
	want := []string{`log {"id":1,"level":"info","message":"Rolling setup back on cp.","time":"2026-12-05T01:02:03Z"}`, `status {"status":"done"}`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s", strings.Join(got, "\n"))
	}
	rec := do(t, handler(Stores{Rollbacks: &fakeRollbacks{}}), http.MethodGet, "/api/v1/rollbacks/"+uuid.NewString()+"/logs", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Rollback not found" {
		t.Errorf("unknown rollback: %d %+v", rec.Code, p)
	}

	// One that deletes its cluster goes with it as it finishes, which ends the stream as done
	srv = httptest.NewServer(handler(Stores{Rollbacks: &fakeRollbacks{status: rollback.Running, goneAfter: 2}}))
	defer srv.Close()
	resp, err = getSignedIn(srv.URL + "/api/v1/rollbacks/" + uuid.NewString() + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got = nil
	for _, e := range readEvents(t, resp.Body) {
		got = append(got, e.name+" "+e.data)
	}
	if want := []string{`status {"status":"running"}`, `status {"status":"done"}`}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events of a rollback that went:\n%s", strings.Join(got, "\n"))
	}
}
