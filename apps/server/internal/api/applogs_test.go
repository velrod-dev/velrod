package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

type fakeTailer struct {
	lines []services.AppLine
	err   error
	env   projects.Environment
	only  *uuid.UUID
	from  time.Time
}

func (f *fakeTailer) Tail(_ context.Context, env projects.Environment, only *uuid.UUID, from time.Time) (func(func(services.AppLine) error) error, error) {
	f.env, f.only, f.from = env, only, from
	if f.err != nil {
		return nil, f.err
	}
	return func(send func(services.AppLine) error) error {
		for _, l := range f.lines {
			if err := send(l); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// What was printed right before a stream ends still arrives, to the last line.
func TestStreamProjectLogsToTheLastLine(t *testing.T) {
	tail := &fakeTailer{}
	for i := range 50 {
		tail.lines = append(tail.lines, services.AppLine{ServiceID: testServiceID, Replica: "api-1", Text: fmt.Sprintf("line %d", i)})
	}
	h := handler(Stores{Projects: &fakeProjects{list: []projects.Project{testProject}}, AppLogs: tail})
	rec := do(t, h, http.MethodGet, "/api/v1/projects/"+testProject.ID.String()+"/logs", "")
	if got := strings.Count(rec.Body.String(), "event: log\n"); got != len(tail.lines) || !strings.Contains(rec.Body.String(), `"text":"line 49"`) {
		t.Errorf("%d of %d lines arrived", got, len(tail.lines))
	}
}

func TestStreamProjectLogs(t *testing.T) {
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	tail := &fakeTailer{lines: []services.AppLine{{At: at, ServiceID: testServiceID, Replica: "api-1", Text: "listening on :80"}}}
	h := handler(Stores{Projects: &fakeProjects{list: []projects.Project{testProject}}, AppLogs: tail})
	path := "/api/v1/projects/" + testProject.ID.String() + "/logs"

	before := time.Now()
	rec := do(t, h, http.MethodGet, path+"?since=1h&service="+testServiceID.String(), "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" ||
		!strings.Contains(body, `event: log`) || !strings.Contains(body, `"text":"listening on :80"`) || !strings.Contains(body, `"replica":"api-1"`) {
		t.Fatalf("status %d, body %s", rec.Code, body)
	}
	if tail.env != testProject.Environment || tail.only == nil || *tail.only != testServiceID ||
		tail.from.After(before.Add(-time.Hour+time.Second)) || tail.from.Before(before.Add(-time.Hour-time.Minute)) {
		t.Errorf("tailed %+v for %v from %v", tail.env, tail.only, tail.from)
	}

	// The default range, every service
	do(t, h, http.MethodGet, path, "")
	if tail.only != nil || time.Since(tail.from) > 16*time.Minute {
		t.Errorf("by default tailed %v from %v", tail.only, tail.from)
	}

	// A cluster Velrod can't reach is an event, since an EventSource can't read an error's body
	tail.err = errors.New("ssh: handshake failed")
	rec = do(t, h, http.MethodGet, path, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: problem") ||
		!strings.Contains(rec.Body.String(), "Velrod couldn't reach Lab: ssh: handshake failed") {
		t.Errorf("unreachable: status %d, body %s", rec.Code, rec.Body.String())
	}

	if rec := do(t, h, http.MethodGet, "/api/v1/projects/"+uuid.NewString()+"/logs", ""); rec.Code != http.StatusNotFound {
		t.Errorf("no such project: status %d", rec.Code)
	}
}
