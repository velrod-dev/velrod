package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

// AppLogTailer follows what a project's services print, as *services.Tailer does.
type AppLogTailer interface {
	Tail(ctx context.Context, env projects.Environment, only *uuid.UUID, since time.Time) (func(send func(services.AppLine) error) error, error)
}

var logsSince = map[LogsSince]time.Duration{Since15M: 15 * time.Minute, Since1H: time.Hour, Since6H: 6 * time.Hour, Since24H: 24 * time.Hour}

// StreamProjectLogs follows what the project's services print, as Server-Sent Events.
func (s *server) StreamProjectLogs(ctx context.Context, req StreamProjectLogsRequestObject) (StreamProjectLogsResponseObject, error) {
	p, err := s.Projects.Get(ctx, req.ProjectID)
	if errors.Is(err, projects.ErrNotFound) {
		return StreamProjectLogs404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	since := logsSince[Since15M]
	if req.Params.Since != nil {
		if d, ok := logsSince[*req.Params.Since]; ok {
			since = d
		}
	}
	return &appLogStream{ctx: ctx, tail: s.AppLogs, env: p.Environment, only: req.Params.Service, from: time.Now().Add(-since)}, nil
}

type appLogStream struct {
	ctx  context.Context
	tail AppLogTailer
	env  projects.Environment
	only *uuid.UUID
	from time.Time
}

func (l *appLogStream) VisitStreamProjectLogsResponse(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.Flush()

	// Once the response has started, a failure is an event in it: an EventSource can't read an error's body
	follow, err := l.tail.Tail(l.ctx, l.env, l.only, l.from)
	if err != nil {
		if l.ctx.Err() == nil {
			data, _ := json.Marshal(map[string]string{"detail": fmt.Sprintf("Velrod couldn't reach %s: %v", l.env.ClusterName, err)})
			_, _ = fmt.Fprintf(w, "event: problem\ndata: %s\n\n", data)
			_ = rc.Flush()
		}
		return nil
	}
	lines := make(chan services.AppLine, 64)
	ended := make(chan error, 1)
	ctx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	go func() {
		ended <- follow(func(line services.AppLine) error {
			select {
			case lines <- line:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	keepAlive := time.NewTicker(keepAliveInterval)
	defer keepAlive.Stop()
	for {
		select {
		case line := <-lines:
			data, err := json.Marshal(AppLogLine{At: line.At, ServiceID: line.ServiceID, Replica: line.Replica, Text: line.Text})
			if err != nil {
				return nil
			}
			if _, err := fmt.Fprintf(w, "event: log\ndata: %s\n\n", data); err != nil {
				return nil
			}
			// Lines come in bursts, as a backlog; one flush once they stop coming carries them together
			if len(lines) == 0 {
				_ = rc.Flush()
			}
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil || rc.Flush() != nil {
				return nil
			}
		case err := <-ended:
			if err != nil && l.ctx.Err() == nil {
				slog.Warn("app log stream ended early", "cluster", l.env.ClusterName, "err", err)
			}
			return nil
		}
	}
}
