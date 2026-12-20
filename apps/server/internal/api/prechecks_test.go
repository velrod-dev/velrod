package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// fakePrechecks keeps runs in memory. Its run's status and log can change while a stream reads them.
type fakePrechecks struct {
	mu       sync.Mutex
	started  []uuid.UUID
	startErr error
	// picked holds the picks of each StartFixes call
	picked []precheck.FixPick
	latest *precheck.Run
	status precheck.RunStatus
	lines  []precheck.LogLine
	// polled is told about every status read, so a test can change things between them
	polled chan struct{}
	// undoFixes is what the last StartRollback was asked; rollbackErr what it returns
	undoFixes   *bool
	rollbackErr error
	applied     []precheck.AppliedFix
	// startedNodes are the nodes StartNode was asked to check, and startNodeErr what it returns
	startedNodes []uuid.UUID
	startNodeErr error
	// rolledBackNodes are the nodes StartNodeRollback was asked to roll back
	rolledBackNodes []uuid.UUID
}

func (f *fakePrechecks) StartNodeRollback(_ context.Context, nodeID uuid.UUID, undoFixes bool) (rollback.Rollback, error) {
	f.undoFixes = &undoFixes
	f.rolledBackNodes = append(f.rolledBackNodes, nodeID)
	if f.rollbackErr != nil {
		return rollback.Rollback{}, f.rollbackErr
	}
	return rollback.Rollback{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &nodeID, Step: rollback.StepChecks, UndoFixes: undoFixes, Status: rollback.Queued,
		CreatedAt: time.Now()}, nil
}

func (f *fakePrechecks) AppliedNodeFixes(_ context.Context, nodeID uuid.UUID) ([]precheck.AppliedFix, error) {
	if f.applied == nil {
		return nil, precheck.ErrNodeNotFound
	}
	return f.applied, nil
}

func (f *fakePrechecks) StartNode(_ context.Context, nodeID uuid.UUID) (precheck.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startedNodes = append(f.startedNodes, nodeID)
	if f.startNodeErr != nil {
		return precheck.Run{}, f.startNodeErr
	}
	return precheck.Run{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &nodeID, Status: precheck.RunQueued, CreatedAt: time.Now()}, nil
}

func (f *fakePrechecks) LatestNode(_ context.Context, nodeID uuid.UUID) (precheck.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.latest == nil || f.latest.NodeID == nil || *f.latest.NodeID != nodeID {
		return precheck.Run{}, precheck.ErrNoRun
	}
	return *f.latest, nil
}

func (f *fakePrechecks) StartRollback(_ context.Context, clusterID uuid.UUID, undoFixes bool) (rollback.Rollback, error) {
	f.undoFixes = &undoFixes
	if f.rollbackErr != nil {
		return rollback.Rollback{}, f.rollbackErr
	}
	return rollback.Rollback{ID: uuid.New(), ClusterID: clusterID, Step: rollback.StepChecks, UndoFixes: undoFixes, Status: rollback.Queued, CreatedAt: time.Now()}, nil
}

func (f *fakePrechecks) AppliedFixes(_ context.Context, clusterID uuid.UUID) ([]precheck.AppliedFix, error) {
	if f.applied == nil {
		return nil, precheck.ErrClusterNotFound
	}
	return f.applied, nil
}

func (f *fakePrechecks) Start(_ context.Context, clusterID uuid.UUID) (precheck.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, clusterID)
	if f.startErr != nil {
		return precheck.Run{}, f.startErr
	}
	return precheck.Run{ID: uuid.New(), ClusterID: clusterID, Status: precheck.RunQueued, CreatedAt: time.Now()}, nil
}

func (f *fakePrechecks) StartFixes(_ context.Context, runID uuid.UUID, picks []precheck.FixPick) (precheck.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.picked = append(f.picked, picks...)
	if f.startErr != nil {
		return precheck.Run{}, f.startErr
	}
	fixes := make([]precheck.RunFix, len(picks))
	for i, p := range picks {
		fixes[i] = precheck.RunFix{NodeID: p.NodeID, Check: p.Check, Title: "Swap", Fix: precheck.Fix{Summary: "Turns swap off.", Commands: []string{"swapoff -a"}}}
	}
	return precheck.Run{ID: uuid.New(), ClusterID: uuid.New(), Status: precheck.RunQueued, CreatedAt: time.Now(), Fixes: fixes}, nil
}

func (f *fakePrechecks) Latest(_ context.Context, clusterID uuid.UUID) (precheck.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.latest == nil || f.latest.ClusterID != clusterID {
		return precheck.Run{}, precheck.ErrNoRun
	}
	return *f.latest, nil
}

func (f *fakePrechecks) Status(context.Context, uuid.UUID) (precheck.RunStatus, error) {
	f.mu.Lock()
	status := f.status
	f.mu.Unlock()
	if status == "" {
		return "", precheck.ErrRunNotFound
	}
	if f.polled != nil {
		select {
		case f.polled <- struct{}{}:
		default:
		}
	}
	return status, nil
}

func (f *fakePrechecks) Logs(_ context.Context, _ uuid.UUID, after int64, limit int) ([]precheck.LogLine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []precheck.LogLine
	for _, l := range f.lines {
		if l.ID > after && len(out) < limit {
			out = append(out, l)
		}
	}
	return out, nil
}

func (f *fakePrechecks) set(status precheck.RunStatus, lines ...precheck.LogLine) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
	f.lines = append(f.lines, lines...)
}

func logLine(id int64, node uuid.UUID, level precheck.Level, message string) precheck.LogLine {
	return precheck.LogLine{ID: id, NodeID: node, Time: time.Date(2026, 12, 4, 1, 2, 3, 0, time.UTC), Level: level, Message: message}
}

func TestCreateClusterStartsPrecheck(t *testing.T) {
	body := `{"name": "prod", "cni": "flannel", "nodes": [{"role": "control-plane", "name": "cp", "address": "10.0.0.1", "sshUser": "root"}]}`
	for _, startErr := range []error{nil, errors.New("database down")} {
		prechecks := &fakePrechecks{startErr: startErr}
		rec := do(t, handler(Stores{Prechecks: prechecks}), http.MethodPost, "/api/v1/clusters", body)
		// The cluster exists whether or not its first run could be queued
		if rec.Code != http.StatusCreated {
			t.Fatalf("start error %v: status = %d, want 201", startErr, rec.Code)
		}
		var c Cluster
		if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		if len(prechecks.started) != 1 || prechecks.started[0] != c.ID {
			t.Errorf("started runs for %v, want one for the new cluster %s", prechecks.started, c.ID)
		}
	}
}

func TestGetCluster(t *testing.T) {
	id := uuid.New()
	store := &fakeClusters{list: []clusters.Cluster{{ID: id, Name: "prod", KubernetesVersion: "1.37", CreatedAt: time.Now()}}}
	h := handler(Stores{Clusters: store})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+id.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var c Cluster
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || c.ID != id || c.Name != "prod" {
		t.Errorf("cluster = %+v, %v", c, err)
	}

	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+uuid.NewString(), "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %+v", rec.Code, p)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/clusters/not-a-uuid", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed ID: status = %d, want 400", rec.Code)
	}
}

func TestStartPrecheck(t *testing.T) {
	clusterID := uuid.New()
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantTitle  string
	}{
		{name: "queued", wantStatus: http.StatusAccepted},
		{name: "unknown cluster", err: precheck.ErrClusterNotFound, wantStatus: http.StatusNotFound, wantTitle: "Cluster not found"},
		{name: "already running", err: scope.ErrChecking, wantStatus: http.StatusConflict, wantTitle: "Already checking"},
		{name: "setting up", err: scope.ErrSettingUp, wantStatus: http.StatusConflict, wantTitle: "Setting up"},
		{name: "set up", err: precheck.ErrSetUp, wantStatus: http.StatusConflict, wantTitle: "Set up"},
		{name: "connected", err: scope.ErrConnected, wantStatus: http.StatusConflict, wantTitle: "Connected"},
		{name: "rolling back", err: scope.ErrRollingBack, wantStatus: http.StatusConflict, wantTitle: "Rolling back"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Prechecks: &fakePrechecks{startErr: tt.err}}), http.MethodPost, "/api/v1/clusters/"+clusterID.String()+"/prechecks", "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantTitle != "" {
				if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
					t.Errorf("title = %q, want %q", p.Title, tt.wantTitle)
				}
				return
			}
			var run PrecheckRun
			if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
				t.Fatal(err)
			}
			if run.ClusterID != clusterID || run.Status != PrecheckRunStatusQueued || run.StartedAt != nil || len(run.Nodes) != 0 {
				t.Errorf("run = %+v", run)
			}
			// A plain check applies no fixes, and says so rather than leaving the field out
			if !strings.Contains(rec.Body.String(), `"fixes":[]`) {
				t.Errorf("body = %s, want an empty fixes list", rec.Body)
			}
		})
	}
}

func TestStartNodePrecheck(t *testing.T) {
	nodeID := uuid.New()
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantTitle  string
	}{
		{name: "queued", wantStatus: http.StatusAccepted},
		{name: "unknown node", err: precheck.ErrNodeNotFound, wantStatus: http.StatusNotFound, wantTitle: "Node not found"},
		{name: "already running", err: scope.ErrChecking, wantStatus: http.StatusConflict, wantTitle: "Already checking"},
		{name: "setting up", err: scope.ErrSettingUp, wantStatus: http.StatusConflict, wantTitle: "Setting up"},
		{name: "rolling back", err: scope.ErrRollingBack, wantStatus: http.StatusConflict, wantTitle: "Rolling back"},
		{name: "node set up", err: precheck.ErrNodeSetUp, wantStatus: http.StatusConflict, wantTitle: "Node set up"},
		{name: "came with a connected cluster", err: scope.ErrConnected, wantStatus: http.StatusConflict, wantTitle: "Connected"},
		{name: "cluster not set up", err: precheck.ErrNotSetUp, wantStatus: http.StatusConflict, wantTitle: "Cluster not set up"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prechecks := &fakePrechecks{startNodeErr: tt.err}
			rec := do(t, handler(Stores{Prechecks: prechecks}), http.MethodPost, "/api/v1/nodes/"+nodeID.String()+"/prechecks", "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if len(prechecks.startedNodes) != 1 || prechecks.startedNodes[0] != nodeID {
				t.Errorf("started %v, want %s", prechecks.startedNodes, nodeID)
			}
			if tt.wantTitle != "" {
				if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
					t.Errorf("title = %q, want %q", p.Title, tt.wantTitle)
				}
				return
			}
			var run PrecheckRun
			if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
				t.Fatal(err)
			}
			if run.NodeID == nil || *run.NodeID != nodeID || run.Status != PrecheckRunStatusQueued {
				t.Errorf("run = %+v, want a queued run of node %s", run, nodeID)
			}
		})
	}
}

func TestGetLatestNodePrecheck(t *testing.T) {
	nodeID := uuid.New()
	prechecks := &fakePrechecks{latest: &precheck.Run{ID: uuid.New(), ClusterID: uuid.New(), NodeID: &nodeID, Status: precheck.RunDone,
		CreatedAt: time.Now(), Nodes: []precheck.NodeResults{{NodeID: nodeID, Results: []precheck.Result{{Check: "memory", Title: "Memory", Status: precheck.Passed, Message: "4 GB."}}}}}}
	h := handler(Stores{Prechecks: prechecks})

	rec := do(t, h, http.MethodGet, "/api/v1/nodes/"+nodeID.String()+"/prechecks/latest", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var run PrecheckRun
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if run.NodeID == nil || *run.NodeID != nodeID || len(run.Nodes) != 1 || run.Nodes[0].NodeID != nodeID {
		t.Errorf("run = %+v, want the node's own run with its results", run)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/nodes/"+uuid.NewString()+"/prechecks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not checked" {
		t.Errorf("a node never checked on its own: %d %q, want 404 Not checked", rec.Code, p.Title)
	}
}

func TestFixPrecheckIssues(t *testing.T) {
	runID, nodeID := uuid.New(), uuid.New()
	one := `{"fixes":[{"nodeId":"` + nodeID.String() + `","check":"swap"}]}`
	tests := []struct {
		name       string
		body       string
		err        error
		wantStatus int
		wantTitle  string
	}{
		{name: "queued", body: one, wantStatus: http.StatusAccepted},
		{name: "no picks", body: `{"fixes":[]}`, wantStatus: http.StatusBadRequest, wantTitle: "Invalid fixes"},
		{name: "too many picks", body: `{"fixes":[` + strings.Repeat(`{"nodeId":"`+nodeID.String()+`","check":"swap"},`, maxFixPicks) + `{"nodeId":"` + nodeID.String() + `","check":"swap"}]}`,
			wantStatus: http.StatusBadRequest, wantTitle: "Invalid fixes"},
		{name: "no such fix", body: one, err: fmt.Errorf("%w: the swap check", precheck.ErrNoFix), wantStatus: http.StatusBadRequest, wantTitle: "Invalid fixes"},
		{name: "unknown run", body: one, err: precheck.ErrRunNotFound, wantStatus: http.StatusNotFound, wantTitle: "Run not found"},
		{name: "already running", body: one, err: scope.ErrChecking, wantStatus: http.StatusConflict, wantTitle: "Already checking"},
		{name: "checked again since", body: one, err: precheck.ErrStale, wantStatus: http.StatusConflict, wantTitle: "Checked again since"},
		{name: "setting up", body: one, err: scope.ErrSettingUp, wantStatus: http.StatusConflict, wantTitle: "Setting up"},
		{name: "set up", body: one, err: precheck.ErrSetUp, wantStatus: http.StatusConflict, wantTitle: "Set up"},
		{name: "rolling back", body: one, err: scope.ErrRollingBack, wantStatus: http.StatusConflict, wantTitle: "Rolling back"},
		// A run of one node's fixes waits on what checking it alone does
		{name: "node gone", body: one, err: precheck.ErrNodeNotFound, wantStatus: http.StatusNotFound, wantTitle: "Node not found"},
		{name: "node set up", body: one, err: precheck.ErrNodeSetUp, wantStatus: http.StatusConflict, wantTitle: "Node set up"},
		{name: "connected", body: one, err: scope.ErrConnected, wantStatus: http.StatusConflict, wantTitle: "Connected"},
		{name: "cluster no longer set up", body: one, err: precheck.ErrNotSetUp, wantStatus: http.StatusConflict, wantTitle: "Cluster not set up"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakePrechecks{startErr: tt.err}
			rec := do(t, handler(Stores{Prechecks: store}), http.MethodPost, "/api/v1/prechecks/"+runID.String()+"/fixes", tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.wantTitle != "" {
				if p := decodeProblem(t, rec); p.Title != tt.wantTitle || p.Errors == nil && tt.wantStatus == http.StatusBadRequest {
					t.Errorf("problem = %+v, want %q with field errors", p, tt.wantTitle)
				}
				return
			}
			var run PrecheckRun
			if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
				t.Fatal(err)
			}
			want := []precheck.FixPick{{NodeID: nodeID, Check: "swap"}}
			if !slices.Equal(store.picked, want) || run.Status != PrecheckRunStatusQueued || len(run.Fixes) != 1 || run.Fixes[0].NodeID != nodeID || run.Fixes[0].Fix.Commands[0] != "swapoff -a" {
				t.Errorf("picked %+v; run = %+v", store.picked, run)
			}
		})
	}
}

func TestGetLatestPrecheck(t *testing.T) {
	clusterID, nodeID := uuid.New(), uuid.New()
	started := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	run := precheck.Run{
		ID: uuid.New(), ClusterID: clusterID, Status: precheck.RunDone,
		CreatedAt: started, StartedAt: started, FinishedAt: started.Add(time.Second),
		Nodes: []precheck.NodeResults{{NodeID: nodeID, Results: []precheck.Result{
			{Check: "memory", Title: "Memory", Status: precheck.Warning, Message: "968 MB."},
			{Check: "swap", Title: "Swap", Status: precheck.Warning, Message: "On.", Fix: &precheck.Fix{Summary: "Turns swap off.", Commands: []string{"swapoff -a"}}},
		}}},
	}
	store := &fakeClusters{list: []clusters.Cluster{{ID: clusterID}, {ID: uuid.New()}}}
	h := handler(Stores{Clusters: store, Prechecks: &fakePrechecks{latest: &run}})

	rec := do(t, h, http.MethodGet, "/api/v1/clusters/"+clusterID.String()+"/prechecks/latest", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got PrecheckRun
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != PrecheckRunStatusDone || got.Error != nil || got.FinishedAt == nil || !got.FinishedAt.Equal(started.Add(time.Second)) ||
		len(got.Nodes) != 1 || got.Nodes[0].NodeID != nodeID || got.Nodes[0].Results[0] != (PrecheckResult{Check: "memory", Title: "Memory", Status: PrecheckStatusWarning, Message: "968 MB."}) {
		t.Errorf("run = %+v", got)
	}
	// A fix comes whole, restart included when it's false; a result without one has no fix at all
	var raw struct {
		Nodes []struct{ Results []map[string]json.RawMessage }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if results := raw.Nodes[0].Results; results[0]["fix"] != nil || string(results[1]["fix"]) != `{"commands":["swapoff -a"],"restart":false,"summary":"Turns swap off."}` {
		t.Errorf("fixes = %s and %s", results[0]["fix"], results[1]["fix"])
	}

	// A cluster that was never checked, and one that doesn't exist, are told apart
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+store.list[1].ID.String()+"/prechecks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Not checked yet" {
		t.Errorf("unchecked cluster: %d %+v", rec.Code, p)
	}
	rec = do(t, h, http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/prechecks/latest", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %+v", rec.Code, p)
	}
}

// event is one Server-Sent Event as read off the wire.
type event struct {
	id, name, data string
}

// readEvents reads events from a stream until it ends.
func readEvents(t *testing.T, body io.Reader) []event {
	t.Helper()
	var events []event
	var cur event
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur != (event{}) {
				events = append(events, cur)
			}
			cur = event{}
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			cur.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		}
	}
	return events
}

func TestStreamPrecheckLogs(t *testing.T) {
	nodeID := uuid.New()
	store := &fakePrechecks{polled: make(chan struct{}, 1)}
	store.set(precheck.RunRunning,
		logLine(1, uuid.Nil, precheck.LevelInfo, "Checking cp."),
		logLine(2, nodeID, precheck.LevelSuccess, "SSH login: Logged in as ops."),
	)
	srv := httptest.NewServer(handler(Stores{Prechecks: store}))
	defer srv.Close()

	resp, err := getSignedIn(srv.URL + "/api/v1/prechecks/" + uuid.NewString() + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, headers %v", resp.StatusCode, resp.Header)
	}

	// Lines written while the client follows arrive too, then the final status ends the stream
	go func() {
		<-store.polled
		<-store.polled
		store.set(precheck.RunRunning, logLine(3, nodeID, precheck.LevelWarning, "Memory: 968 MB."))
		<-store.polled
		store.set(precheck.RunDone, logLine(4, uuid.Nil, precheck.LevelWarning, "Finished: 1 passed, 1 warning and 0 failed."))
	}()
	events := readEvents(t, resp.Body)

	var got []string
	for _, e := range events {
		got = append(got, e.id+" "+e.name+" "+e.data)
	}
	node := nodeID.String()
	want := []string{
		`1 log {"id":1,"level":"info","message":"Checking cp.","time":"2026-12-04T01:02:03Z"}`,
		`2 log {"id":2,"level":"success","message":"SSH login: Logged in as ops.","nodeId":"` + node + `","time":"2026-12-04T01:02:03Z"}`,
		` status {"status":"running"}`,
		`3 log {"id":3,"level":"warning","message":"Memory: 968 MB.","nodeId":"` + node + `","time":"2026-12-04T01:02:03Z"}`,
		`4 log {"id":4,"level":"warning","message":"Finished: 1 passed, 1 warning and 0 failed.","time":"2026-12-04T01:02:03Z"}`,
		` status {"status":"done"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestStreamPrecheckLogsResumes(t *testing.T) {
	store := &fakePrechecks{}
	store.set(precheck.RunDone,
		logLine(1, uuid.Nil, precheck.LevelInfo, "one"),
		logLine(2, uuid.Nil, precheck.LevelInfo, "two"),
		logLine(3, uuid.Nil, precheck.LevelInfo, "three"),
	)
	srv := httptest.NewServer(handler(Stores{Prechecks: store}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/prechecks/"+uuid.NewString()+"/logs", nil)
	// What an EventSource sends when it reconnects
	req.Header.Set("Last-Event-ID", "2")
	resp, err := http.DefaultClient.Do(signedIn(req))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := readEvents(t, resp.Body)
	if len(events) != 2 || events[0].id != "3" || events[1].data != `{"status":"done"}` {
		t.Errorf("events = %+v, want line 3 and the final status", events)
	}
}

func TestStreamPrecheckLogsUnknownRun(t *testing.T) {
	rec := do(t, handler(Stores{Prechecks: &fakePrechecks{}}), http.MethodGet, "/api/v1/prechecks/"+uuid.NewString()+"/logs", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Run not found" {
		t.Errorf("unknown run: %d %+v", rec.Code, p)
	}
}

// A stream ends when its client goes away, and when the server shuts down, rather than polling forever.
func TestStreamPrecheckLogsEnds(t *testing.T) {
	for _, how := range []string{"client leaves", "server shuts down"} {
		t.Run(how, func(t *testing.T) {
			store := &fakePrechecks{polled: make(chan struct{}, 1)}
			store.set(precheck.RunRunning)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, shutdown := context.WithCancel(t.Context())
			served := make(chan error, 1)
			tlsConfig, client := testTLS(t)
			go func() { served <- serve(ctx, ln, handler(Stores{Prechecks: store}), tlsConfig) }()

			reqCtx, leave := context.WithCancel(t.Context())
			defer leave()
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://"+ln.Addr().String()+"/api/v1/prechecks/"+uuid.NewString()+"/logs", nil)
			resp, err := client.Do(signedIn(req))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.ProtoMajor != 2 {
				t.Fatalf("streamed over %s, want HTTP/2", resp.Proto)
			}
			<-store.polled

			if how == "client leaves" {
				leave()
				// The stream stops polling within an interval or so; give it a few
				deadline := time.After(5 * time.Second)
				for stopped := false; !stopped; {
					select {
					case <-store.polled:
					case <-time.After(3 * logPollInterval):
						stopped = true
					case <-deadline:
						t.Fatal("the stream kept polling after its client left")
					}
				}
			}
			shutdown()
			select {
			case err := <-served:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the server didn't stop: the stream kept it open")
			}
		})
	}
}

func TestStartChecksRollback(t *testing.T) {
	clusterID := uuid.New()
	url := "/api/v1/clusters/" + clusterID.String() + "/prechecks/rollback"
	for _, tt := range []struct {
		body       string
		err        error
		wantStatus int
		wantTitle  string
	}{
		{`{"undoFixes":true}`, nil, http.StatusAccepted, ""},
		{`{"undoFixes":false}`, nil, http.StatusAccepted, ""},
		{``, nil, http.StatusBadRequest, "Malformed request"},
		{`{"undoFixes":true}`, precheck.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
		{`{"undoFixes":true}`, precheck.ErrNoRun, http.StatusConflict, "Not checked"},
		{`{"undoFixes":true}`, scope.ErrChecking, http.StatusConflict, "Checking"},
		{`{"undoFixes":true}`, scope.ErrSettingUp, http.StatusConflict, "Setting up"},
		{`{"undoFixes":true}`, precheck.ErrSetUp, http.StatusConflict, "Set up"},
		{`{"undoFixes":true}`, scope.ErrRollingBack, http.StatusConflict, "Already rolling back"},
	} {
		store := &fakePrechecks{rollbackErr: tt.err}
		rec := do(t, handler(Stores{Prechecks: store}), http.MethodPost, url, tt.body)
		if rec.Code != tt.wantStatus {
			t.Errorf("%s, %v: status = %d, want %d: %s", tt.body, tt.err, rec.Code, tt.wantStatus, rec.Body)
			continue
		}
		if tt.wantTitle != "" {
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%s, %v: title = %q, want %q", tt.body, tt.err, p.Title, tt.wantTitle)
			}
			continue
		}
		// What the person chose reaches the store, and comes back
		var r Rollback
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || r.Step != RollbackStepChecks || r.UndoFixes == nil ||
			store.undoFixes == nil || *r.UndoFixes != *store.undoFixes || strings.Contains(tt.body, "true") != *r.UndoFixes {
			t.Errorf("%s: rollback = %+v, %v; store got %v", tt.body, r, err, store.undoFixes)
		}
	}
}

func TestStartNodeChecksRollback(t *testing.T) {
	nodeID := uuid.New()
	url := "/api/v1/nodes/" + nodeID.String() + "/prechecks/rollback"
	for _, tt := range []struct {
		body       string
		err        error
		wantStatus int
		wantTitle  string
	}{
		{`{"undoFixes":true}`, nil, http.StatusAccepted, ""},
		{`{"undoFixes":false}`, nil, http.StatusAccepted, ""},
		{``, nil, http.StatusBadRequest, "Malformed request"},
		{`{"undoFixes":true}`, precheck.ErrNodeNotFound, http.StatusNotFound, "Node not found"},
		{`{"undoFixes":true}`, precheck.ErrNoRun, http.StatusConflict, "Not checked"},
		{`{"undoFixes":true}`, scope.ErrChecking, http.StatusConflict, "Checking"},
		{`{"undoFixes":true}`, scope.ErrSettingUp, http.StatusConflict, "Setting up"},
		{`{"undoFixes":true}`, precheck.ErrNodeSetUp, http.StatusConflict, "Node set up"},
		{`{"undoFixes":true}`, scope.ErrRollingBack, http.StatusConflict, "Already rolling back"},
	} {
		store := &fakePrechecks{rollbackErr: tt.err}
		rec := do(t, handler(Stores{Prechecks: store}), http.MethodPost, url, tt.body)
		if rec.Code != tt.wantStatus {
			t.Errorf("%s, %v: status = %d, want %d: %s", tt.body, tt.err, rec.Code, tt.wantStatus, rec.Body)
			continue
		}
		if tt.wantTitle != "" {
			if p := decodeProblem(t, rec); p.Title != tt.wantTitle {
				t.Errorf("%s, %v: title = %q, want %q", tt.body, tt.err, p.Title, tt.wantTitle)
			}
			continue
		}
		var r Rollback
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || r.NodeID == nil || *r.NodeID != nodeID || r.Step != RollbackStepChecks ||
			r.UndoFixes == nil || strings.Contains(tt.body, "true") != *r.UndoFixes || !slices.Equal(store.rolledBackNodes, []uuid.UUID{nodeID}) {
			t.Errorf("%s: rollback = %+v, %v; store rolled back %v", tt.body, r, err, store.rolledBackNodes)
		}
	}
}

func TestListNodeAppliedFixes(t *testing.T) {
	nodeID := uuid.New()
	store := &fakePrechecks{applied: []precheck.AppliedFix{{RunID: uuid.New(), NodeID: nodeID, Check: "forwarding", Title: "IPv4 forwarding", RanAt: time.Now(),
		Fix: precheck.Fix{Summary: "Turns IPv4 forwarding on.", Commands: []string{"sysctl -p f"}, Undo: []string{"rm -f f"}}}}}
	rec := do(t, handler(Stores{Prechecks: store}), http.MethodGet, "/api/v1/nodes/"+nodeID.String()+"/prechecks/applied-fixes", "")
	var list AppliedFixList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusOK || err != nil || len(list.Fixes) != 1 || list.Fixes[0].Undo[0] != "rm -f f" {
		t.Errorf("status %d, list %+v, %v", rec.Code, list, err)
	}
	rec = do(t, handler(Stores{Prechecks: &fakePrechecks{}}), http.MethodGet, "/api/v1/nodes/"+uuid.NewString()+"/prechecks/applied-fixes", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Node not found" {
		t.Errorf("unknown node: %d %+v", rec.Code, p)
	}
}

func TestListAppliedFixes(t *testing.T) {
	clusterID, nodeID := uuid.New(), uuid.New()
	ranAt := time.Date(2026, 12, 5, 1, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60)).UTC()
	store := &fakePrechecks{applied: []precheck.AppliedFix{
		{RunID: uuid.New(), NodeID: nodeID, Check: "swap", Title: "Swap", RanAt: ranAt,
			Fix: precheck.Fix{Summary: "Turns swap off.", Commands: []string{"swapoff -a"}, Undo: []string{"swapon /swapfile"}}},
		{RunID: uuid.New(), NodeID: nodeID, Check: "packages", Title: "Package manager", RanAt: ranAt,
			Fix: precheck.Fix{Summary: "Finishes it.", Commands: []string{"dpkg --configure -a"}, Irreversible: "It can't be."}},
		// Recorded before fixes kept how to undo them
		{RunID: uuid.New(), NodeID: nodeID, Check: "clock", Title: "Clock", RanAt: ranAt, Fix: precheck.Fix{Summary: "Turns time sync on."}},
	}}
	rec := do(t, handler(Stores{Prechecks: store}), http.MethodGet, "/api/v1/clusters/"+clusterID.String()+"/prechecks/applied-fixes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var list AppliedFixList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Fixes) != 3 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if f := list.Fixes[0]; f.Irreversible != nil || len(f.Undo) != 1 || f.RanAt != ranAt.UTC() || f.Summary != "Turns swap off." {
		t.Errorf("swap = %+v", f)
	}
	if f := list.Fixes[1]; f.Irreversible == nil || *f.Irreversible != "It can't be." || f.Undo == nil {
		t.Errorf("packages = %+v", f)
	}
	if f := list.Fixes[2]; f.Irreversible == nil || *f.Irreversible != "It ran before Velrod kept how to undo its fixes." {
		t.Errorf("clock = %+v", f)
	}
	if !strings.Contains(rec.Body.String(), `"undo":[]`) {
		t.Errorf("a fix that can't be undone has no undo list: %s", rec.Body)
	}
	rec = do(t, handler(Stores{Prechecks: &fakePrechecks{}}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/prechecks/applied-fixes", "")
	if p := decodeProblem(t, rec); rec.Code != http.StatusNotFound || p.Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %+v", rec.Code, p)
	}
}
