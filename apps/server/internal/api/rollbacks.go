package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// StartSetupRollback queues a rollback of the cluster's setup, once nothing else runs on its nodes.
func (s *server) StartSetupRollback(ctx context.Context, req StartSetupRollbackRequestObject) (StartSetupRollbackResponseObject, error) {
	rollback, err := s.Setups.StartRollback(ctx, req.ClusterID)
	conflict := func(title, detail string) StartSetupRollbackResponseObject {
		return StartSetupRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartSetupRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrNoRun):
		return conflict("Not set up", "The cluster hasn't been set up, so there's nothing to roll back."), nil
	case errors.Is(err, setup.ErrRunning):
		return conflict("Setting up", "The cluster is being set up. Roll it back once that's over."), nil
	case errors.Is(err, setup.ErrChecking):
		return conflict("Checking", "The cluster's nodes are being checked. Roll setup back once that's over."), nil
	case errors.Is(err, setup.ErrRollingBack):
		return conflict("Already rolling back", "The cluster's setup is being rolled back already; follow that rollback instead."), nil
	case err != nil:
		return nil, err
	}
	return StartSetupRollback202JSONResponse(toAPIRollback(rollback)), nil
}

// GetLatestRollback returns the cluster's most recent rollback.
func (s *server) GetLatestRollback(ctx context.Context, req GetLatestRollbackRequestObject) (GetLatestRollbackResponseObject, error) {
	rollback, err := s.Setups.LatestRollback(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrNoRollback) {
		// Tell an unknown cluster apart from one that hasn't been rolled back
		if _, err := s.Clusters.Get(ctx, req.ClusterID); errors.Is(err, clusters.ErrNotFound) {
			return GetLatestRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
		} else if err != nil {
			return nil, err
		}
		p := problem(http.StatusNotFound, "Not rolled back", "The cluster's setup hasn't been rolled back.")
		return GetLatestRollback404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetLatestRollback200JSONResponse(toAPIRollback(rollback)), nil
}

// StreamRollbackLogs follows a rollback's log as Server-Sent Events, from after the line the client last got.
func (s *server) StreamRollbackLogs(ctx context.Context, req StreamRollbackLogsRequestObject) (StreamRollbackLogsResponseObject, error) {
	if _, err := s.Setups.RollbackStatus(ctx, req.RunID); errors.Is(err, setup.ErrRunNotFound) {
		p := problem(http.StatusNotFound, "Rollback not found", "No rollback has this ID.")
		return StreamRollbackLogs404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	} else if err != nil {
		return nil, err
	}
	status := func(ctx context.Context) (string, error) {
		st, err := s.Setups.RollbackStatus(ctx, req.RunID)
		return string(st), err
	}
	logs := func(ctx context.Context, after int64, limit int) ([]runlog.Line, error) {
		return s.Setups.RollbackLogs(ctx, req.RunID, after, limit)
	}
	return newLogStream(ctx, req.RunID, req.Params.LastEventID, status, logs), nil
}

func toAPIRollback(r setup.Rollback) Rollback {
	out := Rollback{
		ID:         r.ID,
		ClusterID:  r.ClusterID,
		Step:       RollbackStepSetup,
		Status:     SetupRunStatus(r.Status),
		CreatedAt:  r.CreatedAt.UTC(),
		StartedAt:  optionalTime(r.StartedAt),
		FinishedAt: optionalTime(r.FinishedAt),
	}
	if r.Error != "" {
		out.Error = &r.Error
	}
	return out
}
