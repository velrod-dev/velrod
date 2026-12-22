package services

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// PutBackArgs is the job that brings a cluster in step with its services again, once rolling its upgrade back made it
// as it was at Since: it deploys what's live again, where that changed since, and deletes what was deleted since.
type PutBackArgs struct {
	ClusterID uuid.UUID `json:"clusterId"`
	Since     time.Time `json:"since"`
}

func (PutBackArgs) Kind() string { return "put_services_back" }

// InsertOpts has it tried until it works, as nothing else would.
func (PutBackArgs) InsertOpts() river.InsertOpts { return jobs.Endless }

// PutBackWorker puts clusters' services back.
type PutBackWorker struct {
	river.WorkerDefaults[PutBackArgs]
	deployer *Deployer
}

// NewPutBackWorker returns a PutBackWorker that puts services back as d deploys and deletes them.
func NewPutBackWorker(d *Deployer) *PutBackWorker { return &PutBackWorker{deployer: d} }

// Timeout is for deleting several services again, each a few seconds' work, and waiting for a namespace to go, at most 11
// minutes; another try goes on with the rest.
func (w *PutBackWorker) Timeout(*river.Job[PutBackArgs]) time.Duration { return 15 * time.Minute }

func (w *PutBackWorker) NextRetry(job *river.Job[PutBackArgs]) time.Time {
	return jobs.NextTry(job.Attempt)
}

func (w *PutBackWorker) Work(ctx context.Context, job *river.Job[PutBackArgs]) (err error) {
	defer jobs.Recover(&err)
	queue, err := river.ClientFromContextSafely[pgx.Tx](ctx)
	if err != nil {
		return err
	}
	return w.deployer.putBack(ctx, queue, job.Args.ClusterID, job.Args.Since, job.CreatedAt)
}

// putBack does a PutBackArgs' work, asked for then, queueing deploys with queue.
func (d *Deployer) putBack(ctx context.Context, queue *river.Client[pgx.Tx], id uuid.UUID, since, asked time.Time) error {
	// The rollback that queued this ends in a moment
	if err := scope.Hold(ctx, d.store.pool, id); errors.Is(err, scope.ErrUpgrading) || errors.Is(err, scope.ErrRollingBack) {
		return river.JobSnooze(clusterRetry)
	}
	cl, err := d.clusters.Get(ctx, id)
	if errors.Is(err, clusters.ErrNotFound) || err == nil && !projects.TakesProjects(cl) {
		return nil
	}
	if err != nil {
		return err
	}
	// First what was deleted since, as what took its place can have its name
	list, err := d.store.removedSince(ctx, id, since)
	if err != nil {
		return err
	}
	for _, r := range list {
		switch {
		case r.service != uuid.Nil:
			err = errors.Join(err, d.takeDown(ctx, cl, r.env, target{project: r.project, environment: r.env.ID, service: r.service, namespace: r.env.Namespace}))
		case r.reused:
			err = errors.Join(err, d.namespaces.Delete(ctx, cl, r.env))
		default:
			err = errors.Join(err, d.namespaces.Discard(ctx, cl, r.env))
		}
	}
	if err != nil {
		return err
	}
	return d.store.putBack(ctx, queue, id, since, asked)
}

// putBack queues a release of each service on the cluster that went live, stopped or started since then, of what's live
// now, with queue. One with a release on its way is left to that, and one put back since asked, to an earlier try.
func (s *Store) putBack(ctx context.Context, queue *river.Client[pgx.Tx], clusterID uuid.UUID, since, asked time.Time) error {
	rows, _ := s.pool.Query(ctx, `SELECT r.service_id, r.id
		FROM releases r JOIN environments e ON e.id = r.environment_id
			JOIN services s ON s.id = r.service_id JOIN projects p ON p.id = s.project_id
		WHERE e.cluster_id = $1 AND r.status = 'live' AND NOT s.deleting AND NOT p.deleting
			AND (r.finished_at >= $2 OR EXISTS (SELECT 1 FROM service_events v WHERE v.service_id = r.service_id
				AND v.environment_id = r.environment_id AND v.kind IN ('stopped', 'started') AND v.at >= $2))
			AND NOT EXISTS (SELECT 1 FROM releases n WHERE n.service_id = r.service_id AND n.environment_id = r.environment_id
				AND (n.status IN ('queued', 'deploying') OR n.puts_back AND n.created_at >= $3))`, clusterID, since, asked)
	type live struct{ Service, Release uuid.UUID }
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[live])
	if err != nil {
		return err
	}
	queueing := *s
	queueing.jobs = queue
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, l := range list {
			if err := s.lockService(ctx, tx, l.Service); errors.Is(err, ErrNotFound) || errors.Is(err, ErrDeleting) {
				continue
			} else if err != nil {
				return err
			}
			r, err := queueing.queue(ctx, tx, l.Service, &l.Release)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE releases SET puts_back = true WHERE id = $1`, r.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// removed is a service deleted from Velrod, or with no service, a project, whose namespace is reused when another
// project has it by now.
type removed struct {
	project, service uuid.UUID
	env              projects.Environment
	reused           bool
}

// removedSince is what was deleted since then on the cluster, but for the services of a project that's gone too.
func (s *Store) removedSince(ctx context.Context, clusterID uuid.UUID, since time.Time) ([]removed, error) {
	rows, _ := s.pool.Query(ctx, `SELECT w.environment_id, w.namespace, coalesce(w.service_id, $3), coalesce(e.project_id, $3),
			EXISTS (SELECT 1 FROM environments o WHERE o.cluster_id = w.cluster_id AND o.namespace = w.namespace AND o.id <> w.environment_id)
		FROM removed_workloads w LEFT JOIN environments e ON e.id = w.environment_id
		WHERE w.cluster_id = $1 AND w.removed_at >= $2 AND (w.service_id IS NULL OR e.id IS NOT NULL) ORDER BY w.id`, clusterID, since, uuid.Nil)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (removed, error) {
		r := removed{env: projects.Environment{Name: projects.Production, ClusterID: clusterID}}
		err := row.Scan(&r.env.ID, &r.env.Namespace, &r.service, &r.project, &r.reused)
		return r, err
	})
}
