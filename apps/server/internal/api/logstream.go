package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// How often a log stream looks for new lines
	logPollInterval = 400 * time.Millisecond
	// Lines a log stream reads at once
	logBatch = 500
	// An idle stream sends a comment this often, so proxies don't close it
	keepAliveInterval = 15 * time.Second
)

// logStream writes a run's log as Server-Sent Events until the run ends or the client goes away. It streams any kind
// of run, the checks or a setup, through the functions that read its status and its lines.
type logStream struct {
	ctx    context.Context
	runID  uuid.UUID
	status func(ctx context.Context) (string, error)
	lines  func(ctx context.Context, after int64, limit int) ([]runlog.Line, error)
	// ends are the statuses the run ends at, after which no line comes
	ends []string
	// after is the ID of the last line sent
	after int64
}

// runEnds are the statuses checks, setups and rollbacks end at
var runEnds = []string{"done", "failed"}

// newLogStream streams from after the line lastEventID names, which a reconnecting EventSource sends.
func newLogStream(ctx context.Context, runID uuid.UUID, lastEventID *string, status func(context.Context) (string, error),
	lines func(context.Context, int64, int) ([]runlog.Line, error), ends []string) *logStream {
	l := &logStream{ctx: ctx, runID: runID, status: status, lines: lines, ends: ends}
	if lastEventID != nil {
		l.after, _ = strconv.ParseInt(*lastEventID, 10, 64)
	}
	return l
}

func (l *logStream) VisitStreamPrecheckLogsResponse(w http.ResponseWriter) error { return l.serve(w) }

func (l *logStream) VisitStreamSetupLogsResponse(w http.ResponseWriter) error { return l.serve(w) }

func (l *logStream) VisitStreamRollbackLogsResponse(w http.ResponseWriter) error { return l.serve(w) }

func (l *logStream) VisitStreamReleaseLogsResponse(w http.ResponseWriter) error { return l.serve(w) }

func (l *logStream) serve(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	// Asks proxies such as nginx to pass each event on as it comes, not buffer them
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Once the response has started, errors can't become a problem response: the stream just ends
	if err := l.follow(w, http.NewResponseController(w)); err != nil && l.ctx.Err() == nil {
		slog.Warn("log stream ended early", "run", l.runID, "err", err)
	}
	return nil
}

func (l *logStream) follow(w http.ResponseWriter, rc *http.ResponseController) error {
	var sent string
	lastWrite := time.Now()
	ticker := time.NewTicker(logPollInterval)
	defer ticker.Stop()
	for {
		// Status first: the worker writes every line before it marks the run done, so a final status means all lines are in
		status, err := l.status(l.ctx)
		if err != nil {
			return err
		}
		wrote := false
		for {
			lines, err := l.lines(l.ctx, l.after, logBatch)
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
		if slices.Contains(l.ends, status) {
			return nil
		}
		select {
		case <-l.ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func toAPILogLine(l runlog.Line) LogLine {
	out := LogLine{ID: l.ID, Time: l.Time, Level: LogLevel(l.Level), Message: l.Message}
	if l.NodeID != uuid.Nil {
		out.NodeID = &l.NodeID
	}
	return out
}
