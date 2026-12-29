package volumes

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

var (
	//go:embed remove.sh
	removeScript string
	//go:embed drop.sh
	dropScript string
)

// removeTimeout bounds deleting a volume, whose claim the script waits a minute for, and whose folder may be large
const removeTimeout = 15 * time.Minute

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

// Remove deletes the volume from its cluster, with everything in it. It returns an *Error saying why it couldn't.
func (k *Keeper) Remove(ctx context.Context, cl clusters.Cluster, v Volume) error {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	if err := k.unclaim(ctx, cl, v); err != nil {
		return err
	}
	if v.NodeID == nil {
		return nil
	}
	if err := k.sweep(ctx, cl, `c.volume_id = $1`, v.ID); err != nil {
		return err
	}
	if _, err := k.onNode(ctx, cl, *v.NodeID, "id="+v.ID.String()+"\n"+dropScript, ""); err != nil {
		return explain(err, "Velrod couldn't delete its folder on "+v.NodeName)
	}
	return nil
}

// unclaim deletes the volume's claim, and what it's bound to, which a disk of a StorageClass goes with.
func (k *Keeper) unclaim(ctx context.Context, cl clusters.Cluster, v Volume) error {
	root, err := k.planes.LogIn(ctx, cl)
	if err != nil {
		return err
	}
	defer root.Close()
	script := kube.Prelude + "id=" + v.ID.String() + "\nfolder=" + persistentVolume(v.ID) + "\nnamespace=" + remote.Quote(v.Namespace) + "\nclaim=" + remote.Quote(v.Claim) + "\n" + removeScript
	if _, err := asRoot(ctx, root, script, ""); err != nil {
		return explain(err, "Velrod couldn't delete its claim in the cluster")
	}
	return nil
}

// RemoveOf deletes every volume of the environment from its cluster, with everything in them, once its namespace is gone. An
// *Error says which it couldn't, and why.
func (k *Keeper) RemoveOf(ctx context.Context, cl clusters.Cluster, environment uuid.UUID) error {
	list, err := read(ctx, k.store.pool, `v.environment_id = $1 AND v.made_at IS NOT NULL`, environment)
	if err != nil {
		return err
	}
	for _, v := range list {
		if err := k.Remove(ctx, cl, v); err != nil {
			return &Error{fmt.Sprintf("Velrod couldn't delete the volume %s: %s", v.Name, prose.EndSentence(err.Error()))}
		}
		if err := forget(ctx, k.store.pool, v); err != nil {
			return err
		}
	}
	return nil
}

// Undone deletes from the cluster the volumes that were deleted since then, which rolling its upgrade back brought back
// there, without what was in them. Those made since are written again as their services are.
func (k *Keeper) Undone(ctx context.Context, cl clusters.Cluster, since time.Time) error {
	gone, err := k.store.removedSince(ctx, cl.ID, since)
	if err != nil {
		return err
	}
	for _, v := range gone {
		err = errors.Join(err, k.unclaim(ctx, cl, v))
	}
	return err
}
