package services

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// DeleteArgs is the job that deletes a service's objects in its cluster, and then the service.
type DeleteArgs struct {
	ServiceID uuid.UUID `json:"serviceId"`
}

func (DeleteArgs) Kind() string { return "delete_service" }

// InsertOpts has the deletion tried until it works, as nothing else ends it.
func (DeleteArgs) InsertOpts() river.InsertOpts { return jobs.Endless }

// Delete queues the deletion of the service's objects in its cluster, after which the service goes, and returns it as
// it's being deleted. Its volumes go after it too, with everything in them, when asked to; otherwise they stay, for another
// service of the project to take. ErrNotFound is an unknown service; asked again while it's under way, it changes nothing.
func (s *Store) Delete(ctx context.Context, id uuid.UUID, withVolumes bool) (Service, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Service{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var deleting bool
	err = tx.QueryRow(ctx, `SELECT deleting FROM services WHERE id = $1 FOR UPDATE`, id).Scan(&deleting)
	if errors.Is(err, pgx.ErrNoRows) {
		return Service{}, ErrNotFound
	}
	if err != nil {
		return Service{}, err
	}
	if !deleting {
		if _, err := tx.Exec(ctx, `UPDATE services SET deleting = true, problem = NULL WHERE id = $1`, id); err != nil {
			return Service{}, err
		}
		if withVolumes {
			if err := volumes.Condemn(ctx, tx, id); err != nil {
				return Service{}, err
			}
		}
		if _, err := s.jobs.InsertTx(ctx, tx, DeleteArgs{ServiceID: id}, nil); err != nil {
			return Service{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}

// DeleteWorker deletes services' objects, then the services. A try that fails says why on the service, and River
// tries again later, for as long as it takes.
type DeleteWorker struct {
	river.WorkerDefaults[DeleteArgs]
	deployer *Deployer
}

// NewDeleteWorker returns a DeleteWorker that deletes as d.
func NewDeleteWorker(d *Deployer) *DeleteWorker { return &DeleteWorker{deployer: d} }

// deleteTimeout is past the minute making sure of the namespace may take, and the deletions after it.
const deleteTimeout = 3 * time.Minute

func (w *DeleteWorker) Timeout(*river.Job[DeleteArgs]) time.Duration { return deleteTimeout }

func (w *DeleteWorker) NextRetry(job *river.Job[DeleteArgs]) time.Time {
	return jobs.NextTry(job.Attempt)
}

func (w *DeleteWorker) Work(ctx context.Context, job *river.Job[DeleteArgs]) (err error) {
	defer jobs.Recover(&err)
	d, id := w.deployer, job.Args.ServiceID
	svc, err := d.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// A deploy on its way stops at its next step, and would put back what's deleted before then. None begins any more
	if deploying, err := d.store.deploying(ctx, id); err != nil {
		return err
	} else if deploying {
		return river.JobSnooze(busyRetry)
	}
	cl, holds, err := d.holding(ctx, svc.Environment.ClusterID)
	if err != nil {
		return err
	}
	if holds {
		if err := d.takeDown(ctx, cl, svc.Environment, targetOf(svc)); err != nil {
			d.store.failedDeleting(ctx, id, reasonOf(err, "Velrod couldn't delete its objects")+" Velrod will try again.")
			return err
		}
	}
	return d.store.forget(ctx, svc.Environment.ClusterID, id)
}

// holding is the cluster, for a job that deletes services' objects there, and whether it holds any: one that's gone or was
// rolled back has none. While it's upgraded or rolled back, the error has the job wait.
func (d *Deployer) holding(ctx context.Context, id uuid.UUID) (cl clusters.Cluster, holds bool, err error) {
	if err := scope.Hold(ctx, d.store.pool, id); scope.Held(err) {
		return cl, false, river.JobSnooze(clusterRetry)
	}
	cl, err = d.clusters.Get(ctx, id)
	if errors.Is(err, clusters.ErrNotFound) {
		return cl, false, nil
	}
	return cl, err == nil && projects.TakesProjects(cl), err
}

// deploying reports whether a release of the service is being deployed now.
func (s *Store) deploying(ctx context.Context, id uuid.UUID) (deploying bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM releases WHERE service_id = $1 AND status = 'deploying')`, id).Scan(&deploying)
	return deploying, err
}

// takeDown deletes every object Velrod made for the service in the cluster.
func (d *Deployer) takeDown(ctx context.Context, cl clusters.Cluster, env projects.Environment, t target) error {
	conn, err := d.enter(ctx, cl, env, t)
	if err != nil || conn == nil {
		return err
	}
	defer conn.Close()
	return deleteAll(ctx, conn.Clients, t)
}

// enter connects to the cluster to delete the service's objects there, or returns nil when its namespace is gone, and
// they are with it.
func (d *Deployer) enter(ctx context.Context, cl clusters.Cluster, env projects.Environment, t target) (*kube.Conn, error) {
	there, err := d.namespaces.Admit(ctx, cl, projects.Project{ID: t.project, Environment: env}, env)
	if err != nil || !there {
		return nil, err
	}
	return d.connect.Connect(ctx, cl, kube.Deployer)
}

// failedDeleting records why deleting the service's objects failed, for the next try to clear or replace.
func (s *Store) failedDeleting(ctx context.Context, id uuid.UUID, problem string) {
	if _, err := s.pool.Exec(context.WithoutCancel(ctx), `UPDATE services SET problem = $2 WHERE id = $1`, id, problem); err != nil {
		slog.Warn("couldn't record why deleting a service failed", "service", id, "err", err)
	}
}

// forget deletes the service from Velrod, with its settings, variables, releases, status and domains, which its cluster is
// then brought in step with, but for that it was, should rolling the cluster's upgrade back bring it back there. Its volumes
// go next, or stay without it.
func (s *Store) forget(ctx context.Context, clusterID, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return s.forgetIn(ctx, tx, clusterID, id) })
}

func (s *Store) forgetIn(ctx context.Context, tx pgx.Tx, clusterID, id uuid.UUID) error {
	if err := domains.Soon(ctx, tx, clusterID); err != nil {
		return err
	}
	if err := s.volumes.Let(ctx, tx, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `WITH gone AS (DELETE FROM services WHERE id = $1 RETURNING id, project_id)
		INSERT INTO removed_workloads (cluster_id, environment_id, namespace, service_id)
		SELECT e.cluster_id, e.id, e.namespace, gone.id FROM gone JOIN environments e USING (project_id)`, id)
	return err
}
