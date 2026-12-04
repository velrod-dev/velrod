package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/runlog"
	"github.com/darseen/velrod/apps/server/internal/setup"
)

type fakeSetups struct {
	startErr error
	latest   *setup.Run
	status   setup.RunStatus
	lines    []runlog.Line
}

func (f *fakeSetups) Start(_ context.Context, clusterID uuid.UUID) (setup.Run, error) {
	if f.startErr != nil {
		return setup.Run{}, f.startErr
	}
	return setup.Run{ID: uuid.New(), ClusterID: clusterID, Status: setup.RunQueued, CreatedAt: time.Now()}, nil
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
		{setup.ErrRunning, http.StatusConflict, "Already setting up"},
		{setup.ErrChecking, http.StatusConflict, "Checking"},
		{setup.ErrNotChecked, http.StatusConflict, "Not checked"},
		{setup.ErrChecksFailed, http.StatusConflict, "Checks failed"},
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

func TestGetLatestSetup(t *testing.T) {
	clusterID, nodeID := uuid.New(), uuid.New()
	started := time.Date(2026, 12, 4, 1, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	run := setup.Run{ID: uuid.New(), ClusterID: clusterID, Status: setup.RunFailed, Error: "Setup failed on w.", CreatedAt: started, StartedAt: started,
		FinishedAt: started.Add(time.Second),
		Nodes: []setup.NodeStages{{NodeID: nodeID, Stages: []setup.Stage{{
			ID: setup.StageRuntime, Title: "Container runtime", Status: setup.StageFailed, Error: "Apt failed.", StartedAt: started,
			Changes: []setup.Change{{Kind: setup.ChangePackage, Name: "containerd.io", Value: "2.4.2-4", Previous: "1.7.28-1"}},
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
		`"stages":[{"changes":[{"kind":"package","summary":"Upgraded containerd.io to 2.4.2-4, from 1.7.28-1."}],"error":"Apt failed.","stage":"runtime","startedAt":"2026-12-03T22:00:00Z","status":"failed","title":"Container runtime"}]`} {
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
		{ID: 2, NodeID: nodeID, Time: at, Level: runlog.Success, Message: "Container runtime: ready, with nothing to change."},
	}}
	srv := httptest.NewServer(handler(Stores{Setups: store}))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/setups/" + uuid.NewString() + "/logs")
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
		`2 log {"id":2,"level":"success","message":"Container runtime: ready, with nothing to change.","nodeId":"` + nodeID.String() + `","time":"2026-12-04T01:02:03Z"}`,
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
