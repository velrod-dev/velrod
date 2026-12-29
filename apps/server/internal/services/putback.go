package services

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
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
	return w.deployer.putBack(ctx, job.Args.ClusterID, job.Args.Since, job.CreatedAt)
}

// putBack does a PutBackArgs' work, asked for then.
func (d *Deployer) putBack(ctx context.Context, id uuid.UUID, since, asked time.Time) error {
	// The rollback that queued this ends in a moment
	cl, holds, err := d.holding(ctx, id)
	if err != nil || !holds {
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
	if err := errors.Join(err, d.volumes.Undone(ctx, cl, since)); err != nil {
		return err
	}
	return d.store.undone(ctx, id, since, asked)
}

// undone records that rolling the cluster back undid whatever of its services went live, stopped, started or moved since then,
// and settles each, but for those put back since asked, by an earlier try. It can bring back what a cancelled release
// left too, of a service with nothing live.
func (s *Store) undone(ctx context.Context, clusterID uuid.UUID, since, asked time.Time) error {
	return s.settleEach(ctx, true, `e.cluster_id = $1 AND (r.finished_at >= $2 OR st.stopped_changed_at >= $2 OR st.moved_at >= $2 OR r.id IS NULL AND EXISTS (
			SELECT 1 FROM releases a WHERE a.service_id = st.service_id AND a.environment_id = st.environment_id AND a.applied))
		AND NOT EXISTS (SELECT 1 FROM releases n WHERE n.service_id = st.service_id AND n.environment_id = st.environment_id
			AND n.puts_back AND n.created_at >= $3)`, clusterID, since, asked)
}

// SettleAll settles every service that nothing else did or is about to, as when the worker stopped before it could.
func (s *Store) SettleAll(ctx context.Context) error {
	return s.settleEach(ctx, false, `st.astray AND NOT EXISTS (SELECT 1 FROM releases n WHERE n.service_id = st.service_id
		AND n.environment_id = st.environment_id AND n.status IN ('queued', 'deploying')) AND `+jobs.NoneFor("serviceId", "st.service_id"),
		[]string{ClearArgs{}.Kind()})
}

// settleEach settles each service whose settings st, environment e and live release r, if any, meet the condition, astray
// from now on when astray is set.
func (s *Store) settleEach(ctx context.Context, astray bool, where string, args ...any) error {
	rows, _ := s.pool.Query(ctx, `SELECT st.service_id, st.environment_id FROM service_settings st JOIN environments e ON e.id = st.environment_id
			LEFT JOIN releases r ON r.service_id = st.service_id AND r.environment_id = st.environment_id AND r.status = 'live'
		WHERE `+where, args...)
	type one struct{ Service, Environment uuid.UUID }
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[one])
	if err != nil {
		return err
	}
	for _, l := range list {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if err := s.lockService(ctx, tx, l.Service); err != nil {
				return err
			}
			if astray {
				if err := setAstray(ctx, tx, l.Service, l.Environment, true); err != nil {
					return err
				}
			}
			return s.settle(ctx, tx, l.Service, l.Environment)
		})
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrDeleting) {
			return err
		}
	}
	return nil
}

// settle queues what brings the cluster in step with the service again, when it's astray: a release that puts its live one
// back, or a ClearArgs. The service's row is locked in tx already.
func (s *Store) settle(ctx context.Context, tx pgx.Tx, serviceID, envID uuid.UUID) error {
	live, left, err := unsettled(ctx, tx, serviceID, envID)
	switch {
	case err != nil:
		return err
	case left != nil:
		return s.enqueue(ctx, tx, ClearArgs{ServiceID: serviceID})
	case live == nil:
		return nil
	}
	// Velrod's own doing, whoever's release left it so
	r, err := s.queue(actor.With(ctx, actor.Actor{}), tx, serviceID, live)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE releases SET puts_back = true WHERE id = $1`, r.ID)
	return err
}

// unsettled is what the cluster may not be in step with, while no release is on its way, which would settle it as it ends:
// the service's live release, which it may not have, or with none live, the release that left something there. One that
// failed leaves it for the person to fix.
func unsettled(ctx context.Context, tx pgx.Tx, serviceID, envID uuid.UUID) (live, left *uuid.UUID, err error) {
	err = tx.QueryRow(ctx, `SELECT l.id, CASE WHEN l.id IS NULL AND b.status <> 'failed' THEN b.id END
		FROM service_settings st JOIN services s ON s.id = st.service_id JOIN projects p ON p.id = s.project_id
			LEFT JOIN releases l ON l.service_id = st.service_id AND l.environment_id = st.environment_id AND l.status = 'live'
			LEFT JOIN LATERAL (SELECT id, status FROM releases
				WHERE service_id = st.service_id AND environment_id = st.environment_id AND applied
				ORDER BY number DESC LIMIT 1) b ON true
		WHERE st.service_id = $1 AND st.environment_id = $2 AND st.astray AND NOT s.deleting AND NOT p.deleting
			AND NOT EXISTS (SELECT 1 FROM releases n WHERE n.service_id = $1 AND n.environment_id = $2 AND n.status IN ('queued', 'deploying'))`,
		serviceID, envID).Scan(&live, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return live, left, err
}

// setAstray records whether the cluster may not have the service's live release.
func setAstray(ctx context.Context, q execer, serviceID, envID uuid.UUID, astray bool) error {
	_, err := q.Exec(ctx, `UPDATE service_settings SET astray = $3 WHERE service_id = $1 AND environment_id = $2`, serviceID, envID, astray)
	return err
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
