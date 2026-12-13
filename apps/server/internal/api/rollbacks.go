package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// StartSetupRollback queues a rollback of the cluster's setup, once nothing else runs on its nodes.
func (s *server) StartSetupRollback(ctx context.Context, req StartSetupRollbackRequestObject) (StartSetupRollbackResponseObject, error) {
	r, err := s.Setups.StartRollback(ctx, req.ClusterID)
	conflict := func(title, detail string) StartSetupRollbackResponseObject {
		return StartSetupRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartSetupRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrNoRun):
		return conflict("Not set up", "The cluster hasn't been set up, so there's nothing to roll back."), nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The cluster is being set up. Roll it back once that's over."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The cluster's nodes are being checked. Roll setup back once that's over."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Already rolling back", "The cluster is being rolled back already; follow that rollback instead."), nil
	case err != nil:
		return nil, err
	}
	return StartSetupRollback202JSONResponse(toAPIRollback(r)), nil
}

// StartNodeSetupRollback queues a rollback of a joining node's own setup, which drains it and deletes its Node too.
func (s *server) StartNodeSetupRollback(ctx context.Context, req StartNodeSetupRollbackRequestObject) (StartNodeSetupRollbackResponseObject, error) {
	r, err := s.Setups.StartNodeRollback(ctx, req.NodeID)
	conflict := func(title, detail string) StartNodeSetupRollbackResponseObject {
		return StartNodeSetupRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, setup.ErrNodeNotFound):
		return StartNodeSetupRollback404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, setup.ErrNoRun):
		return conflict("Not set up", "The node hasn't been set up on its own, so there's nothing to roll back."), nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The node, or its whole cluster, is being set up. Roll it back once that's over."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The node, or its whole cluster, is being checked. Roll setup back once that's over."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Already rolling back", "The node, or its whole cluster, is being rolled back already; follow that rollback instead."), nil
	case err != nil:
		return nil, err
	}
	return StartNodeSetupRollback202JSONResponse(toAPIRollback(r)), nil
}

// StartChecksRollback queues a rollback of the cluster's checks, which undoes their fixes too if asked.
func (s *server) StartChecksRollback(ctx context.Context, req StartChecksRollbackRequestObject) (StartChecksRollbackResponseObject, error) {
	if req.Body == nil {
		p := problem(http.StatusBadRequest, "Invalid rollback", "Say whether to undo the fixes the checks ran.")
		p.Errors = &[]FieldError{{Field: "undoFixes", Message: "is required"}}
		return StartChecksRollback400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	r, err := s.Prechecks.StartRollback(ctx, req.ClusterID, req.Body.UndoFixes)
	conflict := func(title, detail string) StartChecksRollbackResponseObject {
		return StartChecksRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, precheck.ErrClusterNotFound):
		return StartChecksRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, precheck.ErrNoRun):
		return conflict("Not checked", "The cluster's nodes haven't been checked, so there's nothing to roll back."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The cluster's nodes are being checked. Roll the checks back once that's over."), nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The cluster is being set up, and its setup rests on its checks: once that's over, roll the setup back first."), nil
	case errors.Is(err, precheck.ErrSetUp):
		return conflict("Set up", "The cluster's setup rests on its checks, so roll the setup back first."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Already rolling back", "The cluster is being rolled back already; follow that rollback instead."), nil
	case err != nil:
		return nil, err
	}
	return StartChecksRollback202JSONResponse(toAPIRollback(r)), nil
}

// StartNodeChecksRollback queues a rollback of a joining node's own checks, which undoes their fixes too if asked.
func (s *server) StartNodeChecksRollback(ctx context.Context, req StartNodeChecksRollbackRequestObject) (StartNodeChecksRollbackResponseObject, error) {
	if req.Body == nil {
		p := problem(http.StatusBadRequest, "Invalid rollback", "Say whether to undo the fixes the checks ran.")
		p.Errors = &[]FieldError{{Field: "undoFixes", Message: "is required"}}
		return StartNodeChecksRollback400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	r, err := s.Prechecks.StartNodeRollback(ctx, req.NodeID, req.Body.UndoFixes)
	conflict := func(title, detail string) StartNodeChecksRollbackResponseObject {
		return StartNodeChecksRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, precheck.ErrNodeNotFound):
		return StartNodeChecksRollback404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, precheck.ErrNoRun):
		return conflict("Not checked", "The node hasn't been checked on its own, so there's nothing to roll back."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The node, or its whole cluster, is being checked. Roll the checks back once that's over."), nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The node, or its whole cluster, is being set up. Roll the checks back once that's over."), nil
	case errors.Is(err, precheck.ErrNodeSetUp):
		return conflict("Node set up", "The node's setup rests on its checks, so roll the setup back first."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Already rolling back", "The node, or its whole cluster, is being rolled back already; follow that rollback instead."), nil
	case err != nil:
		return nil, err
	}
	return StartNodeChecksRollback202JSONResponse(toAPIRollback(r)), nil
}

// ListAppliedFixes lists the fixes the cluster's checks ran and no rollback has undone, newest first.
func (s *server) ListAppliedFixes(ctx context.Context, req ListAppliedFixesRequestObject) (ListAppliedFixesResponseObject, error) {
	applied, err := s.Prechecks.AppliedFixes(ctx, req.ClusterID)
	if errors.Is(err, precheck.ErrClusterNotFound) {
		return ListAppliedFixes404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ListAppliedFixes200JSONResponse(toAPIAppliedFixes(applied)), nil
}

// ListNodeAppliedFixes lists the fixes a joining node's own checks ran and no rollback has undone, newest first.
func (s *server) ListNodeAppliedFixes(ctx context.Context, req ListNodeAppliedFixesRequestObject) (ListNodeAppliedFixesResponseObject, error) {
	applied, err := s.Prechecks.AppliedNodeFixes(ctx, req.NodeID)
	if errors.Is(err, precheck.ErrNodeNotFound) {
		return ListNodeAppliedFixes404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ListNodeAppliedFixes200JSONResponse(toAPIAppliedFixes(applied)), nil
}

func toAPIAppliedFixes(applied []precheck.AppliedFix) AppliedFixList {
	out := AppliedFixList{Fixes: make([]AppliedFix, len(applied))}
	for i, a := range applied {
		out.Fixes[i] = AppliedFix{RunID: a.RunID, NodeID: a.NodeID, Check: a.Check, Title: a.Title, Summary: a.Fix.Summary, RanAt: a.RanAt.UTC(),
			Undo: a.Fix.Undo, UndoRestart: a.Fix.UndoRestart}
		if out.Fixes[i].Undo == nil {
			out.Fixes[i].Undo = []string{}
		}
		if ok, why := a.Undoable(); !ok {
			out.Fixes[i].Irreversible = &why
		}
	}
	return out
}

// GetLatestRollback returns the cluster's most recent rollback, of any step.
func (s *server) GetLatestRollback(ctx context.Context, req GetLatestRollbackRequestObject) (GetLatestRollbackResponseObject, error) {
	r, err := s.Rollbacks.Latest(ctx, req.ClusterID)
	if errors.Is(err, rollback.ErrNone) {
		// Tell an unknown cluster apart from one that hasn't been rolled back
		if _, err := s.Clusters.Get(ctx, req.ClusterID); errors.Is(err, clusters.ErrNotFound) {
			return GetLatestRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
		} else if err != nil {
			return nil, err
		}
		p := problem(http.StatusNotFound, "Not rolled back", "The cluster hasn't been rolled back.")
		return GetLatestRollback404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetLatestRollback200JSONResponse(toAPIRollback(r)), nil
}

// GetLatestNodeRollback returns the most recent rollback of a joining node's own steps.
func (s *server) GetLatestNodeRollback(ctx context.Context, req GetLatestNodeRollbackRequestObject) (GetLatestNodeRollbackResponseObject, error) {
	r, err := s.Rollbacks.LatestNode(ctx, req.NodeID)
	switch {
	case errors.Is(err, rollback.ErrNodeNotFound):
		return GetLatestNodeRollback404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, rollback.ErrNone):
		p := problem(http.StatusNotFound, "Not rolled back", "The node hasn't been rolled back on its own.")
		return GetLatestNodeRollback404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	case err != nil:
		return nil, err
	}
	return GetLatestNodeRollback200JSONResponse(toAPIRollback(r)), nil
}

// StreamRollbackLogs follows a rollback's log as Server-Sent Events, from after the line the client last got.
func (s *server) StreamRollbackLogs(ctx context.Context, req StreamRollbackLogsRequestObject) (StreamRollbackLogsResponseObject, error) {
	if _, err := s.Rollbacks.Status(ctx, req.RunID); errors.Is(err, rollback.ErrNotFound) {
		p := problem(http.StatusNotFound, "Rollback not found", "No rollback has this ID.")
		return StreamRollbackLogs404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	} else if err != nil {
		return nil, err
	}
	status := func(ctx context.Context) (string, error) {
		st, err := s.Rollbacks.Status(ctx, req.RunID)
		// Only a rollback that deletes its cluster as it finishes goes while it's followed, so gone means done
		if errors.Is(err, rollback.ErrNotFound) {
			return string(rollback.Done), nil
		}
		return string(st), err
	}
	logs := func(ctx context.Context, after int64, limit int) ([]runlog.Line, error) {
		return s.Rollbacks.Logs(ctx, req.RunID, after, limit)
	}
	return newLogStream(ctx, req.RunID, req.Params.LastEventID, status, logs), nil
}

func toAPIRollback(r rollback.Rollback) Rollback {
	out := Rollback{
		ID:          r.ID,
		ClusterID:   r.ClusterID,
		NodeID:      r.NodeID,
		Step:        RollbackStep(r.Step),
		ThenDelete:  r.ThenDelete,
		Status:      SetupRunStatus(r.Status),
		CreatedAt:   r.CreatedAt.UTC(),
		StartedAt:   optionalTime(r.StartedAt),
		FinishedAt:  optionalTime(r.FinishedAt),
		RequestedBy: requestedBy(r.RequestedBy),
	}
	if r.Step == rollback.StepChecks {
		out.UndoFixes = &r.UndoFixes
	}
	if r.Error != "" {
		out.Error = &r.Error
	}
	return out
}
