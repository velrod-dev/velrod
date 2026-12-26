package projects

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// DeleteArgs is the job that deletes a project's namespace, then its volumes, and then the project.
type DeleteArgs struct {
	ProjectID uuid.UUID `json:"projectId"`
}

func (DeleteArgs) Kind() string { return "delete_project" }

// InsertOpts has the deletion tried until it works, as nothing else ends it.
func (DeleteArgs) InsertOpts() river.InsertOpts { return jobs.Endless }

const (
	// busyRetry is how soon a deletion waiting for a deploy to stop looks again
	busyRetry = 3 * time.Second
	// clusterRetry is how soon one waiting for its cluster's upgrade or rollback does
	clusterRetry = 10 * time.Second
)

// DeleteWorker deletes projects' namespaces, then the projects. A try that fails says why on the project, and River
// tries again later, for as long as it takes, as when the cluster can't be reached for a while.
type DeleteWorker struct {
	river.WorkerDefaults[DeleteArgs]
	store *Store
}

// NewDeleteWorker returns a DeleteWorker that deletes the projects in store.
func NewDeleteWorker(store *Store) *DeleteWorker { return &DeleteWorker{store: store} }

// Timeout is past the longest a namespace is waited for, with as long again for its volumes. Another try goes on with those
// left.
func (w *DeleteWorker) Timeout(*river.Job[DeleteArgs]) time.Duration {
	return 2*deleteTimeout + time.Minute
}

func (w *DeleteWorker) NextRetry(job *river.Job[DeleteArgs]) time.Time {
	return jobs.NextTry(job.Attempt)
}

func (w *DeleteWorker) Work(ctx context.Context, job *river.Job[DeleteArgs]) (err error) {
	defer jobs.Recover(&err)
	id := job.Args.ProjectID
	p, err := w.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// Its services' deploys on their way stop at their next step, and could make the namespace again before then. None
	// begins any more
	if deploying, err := w.store.deploying(ctx, id); err != nil {
		return err
	} else if deploying {
		return river.JobSnooze(busyRetry)
	}
	if err := scope.Hold(ctx, w.store.pool, p.Environment.ClusterID); scope.Held(err) {
		return river.JobSnooze(clusterRetry)
	}
	cl, err := w.store.clusters.Get(ctx, p.Environment.ClusterID)
	switch {
	case errors.Is(err, clusters.ErrNotFound):
		// The cluster went from Velrod, and its projects with it
		return nil
	case err != nil:
		return err
	case TakesProjects(cl):
		// Nothing uses its volumes once its namespace is gone
		err := w.store.namespaces.Delete(ctx, cl, p.Environment)
		if err == nil {
			err = w.store.volumes.RemoveOf(ctx, cl, p.Environment.ID)
		}
		if err != nil {
			w.failed(ctx, id, err)
			return err
		}
	}
	// A cluster rolled back, or about to be deleted with its nodes rolled back, has no namespace left to delete
	return w.store.forget(ctx, p.Environment.ClusterID, id)
}

// failed records why deleting the project's namespace failed: what the cluster said, or that Velrod itself failed.
func (w *DeleteWorker) failed(ctx context.Context, id uuid.UUID, err error) {
	problem := "Velrod couldn't delete the project's namespace. It'll try again."
	if clusterErr, ok := errors.AsType[*ClusterError](err); ok {
		problem = prose.EndSentence(clusterErr.Reason) + " Velrod will try again."
	} else if volumeErr, ok := errors.AsType[*volumes.Error](err); ok {
		problem = volumeErr.Reason + " Velrod will try again."
	}
	if err := w.store.failedDeleting(context.WithoutCancel(ctx), id, problem); err != nil {
		slog.Warn("couldn't record why deleting a project failed", "project", id, "err", err)
	}
}
