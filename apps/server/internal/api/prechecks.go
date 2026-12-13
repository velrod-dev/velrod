package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// StartPrecheck queues a run of the checks on the cluster's nodes.
func (s *server) StartPrecheck(ctx context.Context, req StartPrecheckRequestObject) (StartPrecheckResponseObject, error) {
	run, err := s.Prechecks.Start(ctx, req.ClusterID)
	switch {
	case errors.Is(err, precheck.ErrClusterNotFound):
		return StartPrecheck404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, scope.ErrChecking):
		p := problem(http.StatusConflict, "Already checking", "The cluster's nodes are being checked already; follow that run instead.")
		return StartPrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	case errors.Is(err, scope.ErrSettingUp):
		return StartPrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(settingUp())}, nil
	case errors.Is(err, scope.ErrConnected):
		return StartPrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(connected())}, nil
	case errors.Is(err, precheck.ErrSetUp):
		return StartPrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(setUp())}, nil
	case errors.Is(err, scope.ErrRollingBack):
		return StartPrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(rollingBack())}, nil
	case err != nil:
		return nil, err
	}
	return StartPrecheck202JSONResponse(toAPIRun(run)), nil
}

// StartNodePrecheck queues a run of the checks on one node joining a cluster that's set up.
func (s *server) StartNodePrecheck(ctx context.Context, req StartNodePrecheckRequestObject) (StartNodePrecheckResponseObject, error) {
	run, err := s.Prechecks.StartNode(ctx, req.NodeID)
	conflict := func(p Problem) (StartNodePrecheckResponseObject, error) {
		return StartNodePrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, precheck.ErrNodeNotFound):
		return StartNodePrecheck404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, scope.ErrChecking):
		return conflict(problem(http.StatusConflict, "Already checking", "The node is being checked already, on its own or with its cluster; follow that run instead."))
	case errors.Is(err, scope.ErrSettingUp):
		return conflict(problem(http.StatusConflict, "Setting up", "The node, or its whole cluster, is being set up, so it isn't checked until that's over."))
	case errors.Is(err, scope.ErrRollingBack):
		return conflict(problem(http.StatusConflict, "Rolling back", "The node, or its whole cluster, is being rolled back, so it isn't checked until that's over."))
	case errors.Is(err, scope.ErrConnected):
		return conflict(connected())
	case errors.Is(err, precheck.ErrNodeSetUp):
		return conflict(nodeSetUp())
	case errors.Is(err, precheck.ErrNotSetUp):
		return conflict(clusterNotSetUp())
	case err != nil:
		return nil, err
	}
	return StartNodePrecheck202JSONResponse(toAPIRun(run)), nil
}

// GetLatestNodePrecheck returns the latest run of a node's own checks.
func (s *server) GetLatestNodePrecheck(ctx context.Context, req GetLatestNodePrecheckRequestObject) (GetLatestNodePrecheckResponseObject, error) {
	run, err := s.Prechecks.LatestNode(ctx, req.NodeID)
	switch {
	case errors.Is(err, precheck.ErrNodeNotFound):
		return GetLatestNodePrecheck404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, precheck.ErrNoRun):
		p := problem(http.StatusNotFound, "Not checked", "The node hasn't been checked on its own.")
		return GetLatestNodePrecheck404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	case err != nil:
		return nil, err
	}
	return GetLatestNodePrecheck200JSONResponse(toAPIRun(run)), nil
}

func nodeNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Node not found", "No node has this ID."))
}

func nodeSetUp() Problem {
	return problem(http.StatusConflict, "Node set up", "The node is set up already, and the checks would take what setup changed for problems. Roll its setup back to check it again.")
}

func clusterNotSetUp() Problem {
	return problem(http.StatusConflict, "Cluster not set up", "The node's cluster isn't set up yet, so the cluster's own checks cover it. Check the cluster's nodes from its page.")
}

func settingUp() Problem {
	return problem(http.StatusConflict, "Setting up", "The cluster is being set up, so its nodes aren't checked or fixed until that's over.")
}

func setUp() Problem {
	return problem(http.StatusConflict, "Set up", "The checks ran before the cluster's setup, whose changes they'd take for problems now. Try the setup again, or roll it back to check or fix the nodes again.")
}

// connected says why Velrod neither checks nor sets up a cluster it connected, or the nodes it came with
func connected() Problem {
	return problem(http.StatusConflict, "Connected", "Someone else set this cluster up, and Velrod connected it, so Velrod doesn't check or set up "+
		"the cluster or the nodes it came with. Add workers to it instead: Velrod checks and sets up each one, which then joins the cluster.")
}

func rollingBack() Problem {
	return problem(http.StatusConflict, "Rolling back", "The cluster is being rolled back, so its nodes aren't checked, fixed or set up until that's over.")
}

// maxFixPicks bounds a request's picks; a run of real nodes has far fewer fixes
const maxFixPicks = 500

// FixPrecheckIssues queues a run that applies the picked fixes from a run's results, then checks the nodes again.
func (s *server) FixPrecheckIssues(ctx context.Context, req FixPrecheckIssuesRequestObject) (FixPrecheckIssuesResponseObject, error) {
	if req.Body == nil || len(req.Body.Fixes) == 0 || len(req.Body.Fixes) > maxFixPicks {
		p := problem(http.StatusBadRequest, "Invalid fixes", fmt.Sprintf("Pick between 1 and %d fixes.", maxFixPicks))
		p.Errors = &[]FieldError{{Field: "fixes", Message: fmt.Sprintf("must hold between 1 and %d fixes", maxFixPicks)}}
		return FixPrecheckIssues400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	picks := make([]precheck.FixPick, len(req.Body.Fixes))
	for i, f := range req.Body.Fixes {
		picks[i] = precheck.FixPick{NodeID: f.NodeID, Check: f.Check}
	}
	run, err := s.Prechecks.StartFixes(ctx, req.RunID, picks)
	switch {
	case errors.Is(err, precheck.ErrRunNotFound):
		p := problem(http.StatusNotFound, "Run not found", "No run of the checks has this ID.")
		return FixPrecheckIssues404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	// A run of one node's fixes waits on what checking it alone does
	case errors.Is(err, precheck.ErrNodeNotFound):
		return FixPrecheckIssues404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, scope.ErrConnected):
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(connected())}, nil
	case errors.Is(err, precheck.ErrNodeSetUp):
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(nodeSetUp())}, nil
	case errors.Is(err, precheck.ErrNotSetUp):
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(clusterNotSetUp())}, nil
	case errors.Is(err, scope.ErrChecking):
		p := problem(http.StatusConflict, "Already checking", "The cluster's nodes are being checked already; follow that run instead.")
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	case errors.Is(err, scope.ErrSettingUp):
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(settingUp())}, nil
	case errors.Is(err, precheck.ErrSetUp):
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(setUp())}, nil
	case errors.Is(err, scope.ErrRollingBack):
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(rollingBack())}, nil
	case errors.Is(err, precheck.ErrStale):
		p := problem(http.StatusConflict, "Checked again since", "The cluster's nodes were checked again after this run, so its fixes may not be what they need now. Pick from the latest results.")
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	case errors.Is(err, precheck.ErrNoFix):
		p := problem(http.StatusBadRequest, "Invalid fixes", "Every pick must be a result of the run that has a fix.")
		p.Errors = &[]FieldError{{Field: "fixes", Message: err.Error()}}
		return FixPrecheckIssues400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	case err != nil:
		return nil, err
	}
	return FixPrecheckIssues202JSONResponse(toAPIRun(run)), nil
}

// GetLatestPrecheck returns the cluster's most recent run, with its results once it's done.
func (s *server) GetLatestPrecheck(ctx context.Context, req GetLatestPrecheckRequestObject) (GetLatestPrecheckResponseObject, error) {
	run, err := s.Prechecks.Latest(ctx, req.ClusterID)
	if errors.Is(err, precheck.ErrNoRun) {
		// Tell an unknown cluster apart from one that hasn't been checked
		if _, err := s.Clusters.Get(ctx, req.ClusterID); errors.Is(err, clusters.ErrNotFound) {
			return GetLatestPrecheck404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
		} else if err != nil {
			return nil, err
		}
		p := problem(http.StatusNotFound, "Not checked yet", "The cluster's nodes haven't been checked yet.")
		return GetLatestPrecheck404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetLatestPrecheck200JSONResponse(toAPIRun(run)), nil
}

// StreamPrecheckLogs follows a run's log as Server-Sent Events, from after the line the client last got.
func (s *server) StreamPrecheckLogs(ctx context.Context, req StreamPrecheckLogsRequestObject) (StreamPrecheckLogsResponseObject, error) {
	if _, err := s.Prechecks.Status(ctx, req.RunID); errors.Is(err, precheck.ErrRunNotFound) {
		p := problem(http.StatusNotFound, "Run not found", "No run of the checks has this ID.")
		return StreamPrecheckLogs404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	} else if err != nil {
		return nil, err
	}
	status := func(ctx context.Context) (string, error) {
		st, err := s.Prechecks.Status(ctx, req.RunID)
		return string(st), err
	}
	logs := func(ctx context.Context, after int64, limit int) ([]runlog.Line, error) {
		return s.Prechecks.Logs(ctx, req.RunID, after, limit)
	}
	return newLogStream(ctx, req.RunID, req.Params.LastEventID, status, logs), nil
}

func toAPIRun(r precheck.Run) PrecheckRun {
	out := PrecheckRun{
		ID:          r.ID,
		ClusterID:   r.ClusterID,
		NodeID:      r.NodeID,
		Status:      PrecheckRunStatus(r.Status),
		CreatedAt:   r.CreatedAt.UTC(),
		Nodes:       make([]PrecheckNodeResults, len(r.Nodes)),
		Fixes:       make([]PrecheckRunFix, len(r.Fixes)),
		RequestedBy: requestedBy(r.RequestedBy),
	}
	for i, f := range r.Fixes {
		out.Fixes[i] = PrecheckRunFix{NodeID: f.NodeID, Check: f.Check, Title: f.Title,
			Fix: PrecheckFix{Summary: f.Fix.Summary, Commands: f.Fix.Commands, Restart: f.Fix.Restart}}
	}
	if r.Error != "" {
		out.Error = &r.Error
	}
	if !r.StartedAt.IsZero() {
		started := r.StartedAt.UTC()
		out.StartedAt = &started
	}
	if !r.FinishedAt.IsZero() {
		finished := r.FinishedAt.UTC()
		out.FinishedAt = &finished
	}
	for i, n := range r.Nodes {
		results := make([]PrecheckResult, len(n.Results))
		for j, res := range n.Results {
			results[j] = PrecheckResult{Check: res.Check, Title: res.Title, Status: PrecheckStatus(res.Status), Message: res.Message}
			if f := res.Fix; f != nil {
				results[j].Fix = &PrecheckFix{Summary: f.Summary, Commands: f.Commands, Restart: f.Restart}
			}
		}
		out.Nodes[i] = PrecheckNodeResults{NodeID: n.NodeID, Results: results}
	}
	return out
}
