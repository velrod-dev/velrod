package jobs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/database/migrations"
)

// River's migration SQL marks where the schema prefix goes; the exported files fill in "river."
const schemaTemplate = "/* TEMPLATE: schema */"

// Fails when River is upgraded without exporting its new migrations, or when an export is edited.
func TestMigrationsMatchRiver(t *testing.T) {
	migrator, err := rivermigrate.New(riverpgxv5.New(nil), nil)
	if err != nil {
		t.Fatal(err)
	}

	exported := map[string]bool{}
	for _, v := range migrator.AllVersions() {
		// Version 1 only creates River's own version table, which goose replaces
		if v.Version == 1 {
			continue
		}
		matches, err := fs.Glob(migrations.FS, fmt.Sprintf("*_river_%03d_*.sql", v.Version))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 1 {
			t.Errorf("River migration %03d (%s): want one exported file, found %v", v.Version, v.Name, matches)
			continue
		}
		content, err := fs.ReadFile(migrations.FS, matches[0])
		if err != nil {
			t.Fatal(err)
		}
		for direction, sql := range map[string]string{"up": v.SQLUp, "down": v.SQLDown} {
			want := strings.TrimSpace(strings.ReplaceAll(sql, schemaTemplate, Schema+"."))
			if !strings.Contains(string(content), want) {
				t.Errorf("%s: %s SQL differs from River's version %03d; re-export it", matches[0], direction, v.Version)
			}
		}
		exported[matches[0]] = true
	}

	files, err := fs.Glob(migrations.FS, "*_river_[0-9][0-9][0-9]_*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !exported[f] {
			t.Errorf("%s: River does not have this migration version", f)
		}
	}
}

func TestInterrupted(t *testing.T) {
	cause := errors.New("connection reset")
	stopping, stop := context.WithCancelCause(t.Context())
	stop(errors.New("stop initiated"))
	timedOut, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	remote, cancelRemote := context.WithCancelCause(t.Context())
	cancelRemote(river.ErrJobCancelledRemotely)

	// Stopping, River needs to see the cancellation, whatever else went wrong
	if err := Interrupted(stopping, cause); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Errorf("stopping: err = %v, want it to wrap the cancellation and the cause", err)
	}
	if err := Interrupted(stopping, context.Canceled); err != context.Canceled {
		t.Errorf("stopping, cancelled: err = %v, want it as it is", err)
	}
	for name, ctx := range map[string]context.Context{"running": t.Context(), "timed out": timedOut, "cancelled remotely": remote} {
		if err := Interrupted(ctx, cause); err != nil {
			t.Errorf("%s: err = %v, want nil", name, err)
		}
	}
}

type testArgs struct{}

func (testArgs) Kind() string { return "test_job" }

type testWorker struct {
	river.WorkerDefaults[testArgs]
}

func (testWorker) Work(context.Context, *river.Job[testArgs]) error { return nil }

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestJobRunsOnMigratedSchema(t *testing.T) {
	for _, queue := range []string{river.QueueDefault, Deploys} {
		t.Run(queue, func(t *testing.T) { runsJob(t, queue) })
	}
}

func runsJob(t *testing.T, queue string) {
	t.Helper()
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()

	workers := river.NewWorkers()
	river.AddWorker(workers, &testWorker{})
	worker, err := NewClient(pool, workers)
	if err != nil {
		t.Fatal(err)
	}
	completed, cancel := worker.Subscribe(river.EventKindJobCompleted)
	defer cancel()
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := worker.Stop(stopCtx); err != nil {
			t.Errorf("stop worker: %v", err)
		}
	})

	// The API enqueues with an insert-only client; the worker's client picks the job up
	inserter, err := NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := inserter.Insert(ctx, testArgs{}, &river.InsertOpts{Queue: queue})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case event := <-completed:
		if event.Job.ID != inserted.Job.ID {
			t.Fatalf("completed job %d, want %d", event.Job.ID, inserted.Job.ID)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the job did not complete")
	}
}

func TestNextTry(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: time.Second, 3: 81 * time.Second, 7: 2401 * time.Second, 8: time.Hour, 9_000: time.Hour} {
		if got := time.Until(NextTry(attempt)).Round(time.Second); got != want {
			t.Errorf("after attempt %d: in %v, want %v", attempt, got, want)
		}
	}
}
