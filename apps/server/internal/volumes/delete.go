package volumes

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// ClusterGetter reads a cluster with its nodes, as *clusters.Store does.
type ClusterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
}

// DeleteArgs is the job that deletes a volume, with everything in it.
type DeleteArgs struct {
	VolumeID uuid.UUID `json:"volumeId"`
}

func (DeleteArgs) Kind() string { return "delete_volume" }

// InsertOpts has the deletion tried until it works, as nothing else ends it.
func (DeleteArgs) InsertOpts() river.InsertOpts { return jobs.Endless }

// clusterRetry is how soon a deletion waiting for its cluster's upgrade or rollback looks again
const clusterRetry = 10 * time.Second

// DeleteWorker deletes volumes. A try that fails says why on the volume, and River tries again later, for as long as it
// takes, as when its node can't be reached for a while.
type DeleteWorker struct {
	river.WorkerDefaults[DeleteArgs]
	keeper   *Keeper
	clusters ClusterGetter
}

// NewDeleteWorker returns a DeleteWorker that deletes as k does.
func NewDeleteWorker(k *Keeper, clusters ClusterGetter) *DeleteWorker {
	return &DeleteWorker{keeper: k, clusters: clusters}
}

func (w *DeleteWorker) Timeout(*river.Job[DeleteArgs]) time.Duration {
	return removeTimeout + time.Minute
}

func (w *DeleteWorker) NextRetry(job *river.Job[DeleteArgs]) time.Time {
	return jobs.NextTry(job.Attempt)
}

func (w *DeleteWorker) Work(ctx context.Context, job *river.Job[DeleteArgs]) (err error) {
	defer jobs.Recover(&err)
	s, id := w.keeper.store, job.Args.VolumeID
	v, err := s.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := scope.Hold(ctx, s.pool, v.ClusterID); scope.Held(err) {
		return river.JobSnooze(clusterRetry)
	}
	cl, err := w.clusters.Get(ctx, v.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// One that's rolled back, or about to be, has nothing of it any more
	if v.Made && cl.SetUp && !cl.Deleting {
		if err := w.keeper.Remove(ctx, cl, v); err != nil {
			problem := "Velrod couldn't delete it. It'll try again."
			if reason := reasonOf(err); reason != "" {
				problem = prose.EndSentence(reason) + " Velrod will try again."
			}
			if err := s.failedDeleting(context.WithoutCancel(ctx), id, problem); err != nil {
				slog.Warn("couldn't record why deleting a volume failed", "volume", id, "err", err)
			}
			return err
		}
	}
	return forget(ctx, s.pool, v)
}

// reasonOf is what an error that explains itself says, and empty for any other.
func reasonOf(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Reason
	}
	if e, ok := errors.AsType[*kube.LoginError](err); ok {
		return e.Reason
	}
	return ""
}

// lookEvery is how often Velrod reads what volumes hold
const lookEvery = 10 * time.Minute

// LookArgs is the periodic job that reads what every cluster's volumes hold.
type LookArgs struct{}

func (LookArgs) Kind() string { return "look_at_volumes" }

// InsertOpts tries once, since the next comes soon, and has no two wait at once.
func (LookArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

// Periodic reads what volumes hold every few minutes, and when the worker starts.
func Periodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(lookEvery), func() (river.JobArgs, *river.InsertOpts) { return LookArgs{}, nil },
		&river.PeriodicJobOpts{ID: LookArgs{}.Kind(), RunOnStart: true})
}

// ClusterLister lists the clusters Velrod knows, as *clusters.Store does.
type ClusterLister interface {
	List(ctx context.Context) ([]clusters.Cluster, error)
}

// LookWorker reads what volumes hold.
type LookWorker struct {
	river.WorkerDefaults[LookArgs]
	keeper   *Keeper
	clusters ClusterLister
}

// NewLookWorker returns a LookWorker that reads as k does.
func NewLookWorker(k *Keeper, clusters ClusterLister) *LookWorker {
	return &LookWorker{keeper: k, clusters: clusters}
}

func (w *LookWorker) Timeout(*river.Job[LookArgs]) time.Duration { return lookTimeout + time.Minute }

func (w *LookWorker) Work(ctx context.Context, _ *river.Job[LookArgs]) (err error) {
	defer jobs.Recover(&err)
	list, err := w.clusters.List(ctx)
	if err != nil {
		return err
	}
	var each jobs.Group
	for _, cl := range list {
		if !cl.SetUp || cl.Deleting {
			continue
		}
		each.Go(func() {
			if err := w.keeper.Look(ctx, cl); err != nil {
				slog.Debug("couldn't read what a cluster's volumes hold", "cluster", cl.Name, "err", err)
			}
		})
	}
	return each.Wait()
}
