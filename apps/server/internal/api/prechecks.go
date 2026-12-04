package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/precheck"
)

const (
	// How often a log stream looks for new lines
	logPollInterval = 400 * time.Millisecond
	// Lines a log stream reads at once
	logBatch = 500
	// An idle stream sends a comment this often, so proxies don't close it
	keepAliveInterval = 15 * time.Second
)

// StartPrecheck queues a run of the checks on the cluster's nodes.
func (s *server) StartPrecheck(ctx context.Context, req StartPrecheckRequestObject) (StartPrecheckResponseObject, error) {
	run, err := s.Prechecks.Start(ctx, req.ClusterID)
	switch {
	case errors.Is(err, precheck.ErrClusterNotFound):
		return StartPrecheck404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, precheck.ErrRunning):
		p := problem(http.StatusConflict, "Already checking", "The cluster's nodes are being checked already; follow that run instead.")
		return StartPrecheck409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	case err != nil:
		return nil, err
	}
	return StartPrecheck202JSONResponse(toAPIRun(run)), nil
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
	case errors.Is(err, precheck.ErrRunning):
		p := problem(http.StatusConflict, "Already checking", "The cluster's nodes are being checked already; follow that run instead.")
		return FixPrecheckIssues409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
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
	stream := &logStream{ctx: ctx, store: s.Prechecks, runID: req.RunID}
	if id := req.Params.LastEventID; id != nil {
		stream.after, _ = strconv.ParseInt(*id, 10, 64)
	}
	return stream, nil
}

// logStream writes a run's log as Server-Sent Events until the run ends or the client goes away.
type logStream struct {
	ctx   context.Context
	store PrecheckStore
	runID uuid.UUID
	// after is the ID of the last line sent
	after int64
}

func (l *logStream) VisitStreamPrecheckLogsResponse(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	// Asks proxies such as nginx to pass each event on as it comes, not buffer them
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Once the response has started, errors can't become a problem response: the stream just ends
	if err := l.follow(w, http.NewResponseController(w)); err != nil && l.ctx.Err() == nil {
		slog.Warn("pre-check log stream ended early", "run", l.runID, "err", err)
	}
	return nil
}

func (l *logStream) follow(w http.ResponseWriter, rc *http.ResponseController) error {
	var sent precheck.RunStatus
	lastWrite := time.Now()
	ticker := time.NewTicker(logPollInterval)
	defer ticker.Stop()
	for {
		// Status first: the worker writes every line before it marks the run done, so a final status means all lines are in
		status, err := l.store.Status(l.ctx, l.runID)
		if err != nil {
			return err
		}
		wrote := false
		for {
			lines, err := l.store.Logs(l.ctx, l.runID, l.after, logBatch)
			if err != nil {
				return err
			}
			for _, line := range lines {
				data, err := json.Marshal(toAPILogLine(line))
				if err != nil {
					return err
				}
				if _, err := fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", line.ID, data); err != nil {
					return err
				}
				l.after, wrote = line.ID, true
			}
			if len(lines) < logBatch {
				break
			}
		}
		if status != sent {
			if _, err := fmt.Fprintf(w, "event: status\ndata: {\"status\":%q}\n\n", status); err != nil {
				return err
			}
			sent, wrote = status, true
		}
		if !wrote && time.Since(lastWrite) >= keepAliveInterval {
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return err
			}
			wrote = true
		}
		if wrote {
			if err := rc.Flush(); err != nil {
				return err
			}
			lastWrite = time.Now()
		}
		if status == precheck.RunDone || status == precheck.RunFailed {
			return nil
		}
		select {
		case <-l.ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func toAPIRun(r precheck.Run) PrecheckRun {
	out := PrecheckRun{
		ID:        r.ID,
		ClusterID: r.ClusterID,
		Status:    PrecheckRunStatus(r.Status),
		CreatedAt: r.CreatedAt.UTC(),
		Nodes:     make([]PrecheckNodeResults, len(r.Nodes)),
		Fixes:     make([]PrecheckRunFix, len(r.Fixes)),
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

func toAPILogLine(l precheck.LogLine) PrecheckLogLine {
	out := PrecheckLogLine{ID: l.ID, Time: l.Time.UTC(), Level: LogLevel(l.Level), Message: l.Message}
	if l.NodeID != uuid.Nil {
		out.NodeID = &l.NodeID
	}
	return out
}
