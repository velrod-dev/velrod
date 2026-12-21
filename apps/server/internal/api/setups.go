package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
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
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Already setting up", "The cluster is being set up already; follow that setup instead."), nil
	case errors.Is(err, scope.ErrConnected):
		return StartSetup409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(connected())}, nil
	case errors.Is(err, setup.ErrSetUp):
		return conflict("Already set up", "The cluster is set up already. To set it up again, roll the setup back first."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The cluster's nodes are being checked. Set them up once the checks pass."), nil
	case errors.Is(err, scope.ErrRollingBack):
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

// StartNodeSetup queues a setup of one node joining a cluster that's set up, once its own clean check allows it.
func (s *server) StartNodeSetup(ctx context.Context, req StartNodeSetupRequestObject) (StartNodeSetupResponseObject, error) {
	run, err := s.Setups.StartNode(ctx, req.NodeID)
	conflict := func(title, detail string) StartNodeSetupResponseObject {
		return StartNodeSetup409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, setup.ErrNodeNotFound):
		return StartNodeSetup404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Already setting up", "The node, or its whole cluster, is being set up already; follow that setup instead."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The node, or its whole cluster, is being checked. Set it up once the checks pass."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Rolling back", "The node, or its whole cluster, is being rolled back, so it isn't set up until that's over."), nil
	case errors.Is(err, setup.ErrClusterNotSetUp):
		return conflict("Cluster not set up", "The node's cluster isn't set up yet, so the cluster's own setup covers it. Set the cluster up from its page."), nil
	case errors.Is(err, scope.ErrConnected):
		return StartNodeSetup409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(connected())}, nil
	case errors.Is(err, setup.ErrNodeSetUp):
		return conflict("Already set up", "The node is set up already, on its own or with its cluster."), nil
	case errors.Is(err, setup.ErrNotChecked):
		return conflict("Not checked", "The node must pass a check of its own before setup, and it hasn't, or its checks were rolled back since. Check it first."), nil
	case errors.Is(err, setup.ErrChecksFailed):
		return conflict("Checks failed", "The node's latest check found problems that would make setup fail. Fix them, then check it again."), nil
	case err != nil:
		return nil, err
	}
	return StartNodeSetup202JSONResponse(toAPISetup(run)), nil
}

// GetLatestNodeSetup returns the most recent setup of a node's own, with its stages.
func (s *server) GetLatestNodeSetup(ctx context.Context, req GetLatestNodeSetupRequestObject) (GetLatestNodeSetupResponseObject, error) {
	run, err := s.Setups.LatestNode(ctx, req.NodeID)
	switch {
	case errors.Is(err, setup.ErrNodeNotFound):
		return GetLatestNodeSetup404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, setup.ErrNoRun):
		p := problem(http.StatusNotFound, "Not set up", "The node hasn't been set up on its own.")
		return GetLatestNodeSetup404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	case err != nil:
		return nil, err
	}
	return GetLatestNodeSetup200JSONResponse(toAPISetup(run)), nil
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
	return newLogStream(ctx, req.RunID, req.Params.LastEventID, status, logs, runEnds), nil
}

// optionalTime is t, or nil when it's zero. Times come from the database in UTC, which the API always speaks.
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// requestedBy is the name of whoever asked for a run, or nil for one from before Velrod recorded it.
func requestedBy(a actor.Actor) *string {
	if a.Name == "" {
		return nil
	}
	return &a.Name
}

func toAPISetup(r setup.Run) SetupRun {
	out := SetupRun{
		ID:          r.ID,
		ClusterID:   r.ClusterID,
		NodeID:      r.NodeID,
		Status:      SetupRunStatus(r.Status),
		CreatedAt:   r.CreatedAt,
		StartedAt:   optionalTime(r.StartedAt),
		FinishedAt:  optionalTime(r.FinishedAt),
		Nodes:       make([]SetupNode, len(r.Nodes)),
		RequestedBy: requestedBy(r.RequestedBy),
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
