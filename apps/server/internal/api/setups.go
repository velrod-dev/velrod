package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// StartSetup queues a setup of the cluster's nodes, once a clean check allows it.
func (s *server) StartSetup(ctx context.Context, req StartSetupRequestObject) (StartSetupResponseObject, error) {
	run, err := s.Setups.Start(ctx, req.ClusterID)
	conflict := func(title, detail string) StartSetupResponseObject {
		return StartSetup409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartSetup404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrRunning):
		return conflict("Already setting up", "The cluster is being set up already; follow that setup instead."), nil
	case errors.Is(err, setup.ErrSetUp):
		return conflict("Already set up", "The cluster is set up already. To set it up again, roll the setup back first."), nil
	case errors.Is(err, setup.ErrChecking):
		return conflict("Checking", "The cluster's nodes are being checked. Set them up once the checks pass."), nil
	case errors.Is(err, setup.ErrRollingBack):
		return StartSetup409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(rollingBack())}, nil
	case errors.Is(err, setup.ErrNotChecked):
		return conflict("Not checked", "Every node must pass a check before setup, and some haven't been checked, or not since they were added. Check the nodes first."), nil
	case errors.Is(err, setup.ErrChecksFailed):
		return conflict("Checks failed", "The latest check found problems that would make setup fail. Fix them, then check again."), nil
	case err != nil:
		return nil, err
	}
	return StartSetup202JSONResponse(toAPISetup(run)), nil
}

// GetLatestSetup returns the cluster's most recent setup, with each node's stages.
func (s *server) GetLatestSetup(ctx context.Context, req GetLatestSetupRequestObject) (GetLatestSetupResponseObject, error) {
	run, err := s.Setups.Latest(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrNoRun) {
		// Tell an unknown cluster apart from one that hasn't been set up
		if _, err := s.Clusters.Get(ctx, req.ClusterID); errors.Is(err, clusters.ErrNotFound) {
			return GetLatestSetup404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
		} else if err != nil {
			return nil, err
		}
		p := problem(http.StatusNotFound, "Not set up yet", "The cluster's nodes haven't been set up yet.")
		return GetLatestSetup404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetLatestSetup200JSONResponse(toAPISetup(run)), nil
}

// StreamSetupLogs follows a setup's log as Server-Sent Events, from after the line the client last got.
func (s *server) StreamSetupLogs(ctx context.Context, req StreamSetupLogsRequestObject) (StreamSetupLogsResponseObject, error) {
	if _, err := s.Setups.Status(ctx, req.RunID); errors.Is(err, setup.ErrRunNotFound) {
		p := problem(http.StatusNotFound, "Setup not found", "No setup has this ID.")
		return StreamSetupLogs404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	} else if err != nil {
		return nil, err
	}
	status := func(ctx context.Context) (string, error) {
		st, err := s.Setups.Status(ctx, req.RunID)
		return string(st), err
	}
	logs := func(ctx context.Context, after int64, limit int) ([]runlog.Line, error) {
		return s.Setups.Logs(ctx, req.RunID, after, limit)
	}
	return newLogStream(ctx, req.RunID, req.Params.LastEventID, status, logs), nil
}

// optionalTime is t in UTC, which the API always speaks, or nil when it's zero.
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func toAPISetup(r setup.Run) SetupRun {
	out := SetupRun{
		ID:         r.ID,
		ClusterID:  r.ClusterID,
		Status:     SetupRunStatus(r.Status),
		CreatedAt:  r.CreatedAt.UTC(),
		StartedAt:  optionalTime(r.StartedAt),
		FinishedAt: optionalTime(r.FinishedAt),
		Nodes:      make([]SetupNode, len(r.Nodes)),
	}
	if r.Error != "" {
		out.Error = &r.Error
	}
	for i, n := range r.Nodes {
		stages := make([]SetupStage, len(n.Stages))
		for j, st := range n.Stages {
			stages[j] = SetupStage{Stage: st.ID, Title: st.Title, Status: SetupStageStatus(st.Status),
				StartedAt: optionalTime(st.StartedAt), FinishedAt: optionalTime(st.FinishedAt), Changes: make([]SetupChange, len(st.Changes))}
			if st.Error != "" {
				stages[j].Error = &st.Error
			}
			for k, c := range st.Changes {
				stages[j].Changes[k] = SetupChange{Kind: SetupChangeKind(c.Kind), Summary: c.Summary()}
			}
		}
		out.Nodes[i] = SetupNode{NodeID: n.NodeID, Stages: stages}
	}
	return out
}
