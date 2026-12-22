package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

var (
	// ErrNotDeployed means the service has no live release to act on.
	ErrNotDeployed = errors.New("the service has no live release")
	// ErrDeploying means a release of the service is queued or deploying, which an action waits for.
	ErrDeploying = errors.New("a release of the service is on its way")
	// ErrStopped means the service runs no replicas, so there are none to restart.
	ErrStopped = errors.New("the service is stopped")
	// ErrReleaseDone means the release has finished, so there's nothing to cancel.
	ErrReleaseDone = errors.New("the release has finished")
)

const (
	// operateTimeout bounds an action on a service's cluster, logging in included
	operateTimeout = 30 * time.Second
	// recordTimeout bounds recording what an action did, once it has
	recordTimeout = 10 * time.Second
	// restartedAnnotation on a Deployment's Pod template is when someone last restarted it, whose change rolls out new
	// replicas as kubectl rollout restart's does
	restartedAnnotation = "velrod.dev/restarted-at"
	// The field managers of what Velrod changes outside a release, which the next release's apply takes back
	restartManager = "velrod-restart"
	scaleManager   = "velrod-scale"
)

// Restart replaces each of the service's replicas with a new one, of the same release, as a deploy rolls them out: the
// old keep serving until the new are ready.
func (d *Deployer) Restart(ctx context.Context, id uuid.UUID) (Service, error) {
	return d.operate(ctx, id, func(svc Service) error {
		if svc.Stopped || svc.Live.Settings.Replicas == 0 {
			return ErrStopped
		}
		return nil
	}, func(ctx context.Context, c kubernetes.Interface, svc Service) (bool, Event, error) {
		patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`, restartedAnnotation, d.now().UTC().Format(time.RFC3339))
		_, err := c.AppsV1().Deployments(svc.Environment.Namespace).Patch(ctx, svc.Hostname, types.StrategicMergePatchType, []byte(patch),
			metav1.PatchOptions{FieldManager: restartManager})
		return svc.Stopped, Event{Kind: EventRestarted, Message: "Restarted its replicas.", Release: svc.Live.Number}, err
	})
}

// Stop stops every replica of the service, until it's started or deployed again.
func (d *Deployer) Stop(ctx context.Context, id uuid.UUID) (Service, error) {
	return d.operate(ctx, id, nil, func(ctx context.Context, c kubernetes.Interface, svc Service) (bool, Event, error) {
		return true, Event{Kind: EventStopped, Message: "Stopped its replicas.", Release: svc.Live.Number}, scale(ctx, c, svc, 0)
	})
}

// Start runs the replicas of the service's live release again, after it was stopped.
func (d *Deployer) Start(ctx context.Context, id uuid.UUID) (Service, error) {
	return d.operate(ctx, id, nil, func(ctx context.Context, c kubernetes.Interface, svc Service) (bool, Event, error) {
		replicas := svc.Live.Settings.Replicas
		return false, Event{Kind: EventStarted, Message: fmt.Sprintf("Started %s of v%d.", prose.Plural(replicas, "replica", "replicas"), svc.Live.Number),
			Release: svc.Live.Number}, scale(ctx, c, svc, replicas)
	})
}

// operate acts on the service's live release in its cluster, holding the service's row so no deploy begins meanwhile,
// then records whether it's stopped and what happened, even once the person who asked is gone. It returns ErrNotFound,
// ErrDeleting, ErrNotDeployed and ErrDeploying when it can't act, scope's errors while its cluster is upgraded or rolled
// back, and check's error when the service isn't in a state to.
func (d *Deployer) operate(ctx context.Context, id uuid.UUID, check func(Service) error,
	act func(context.Context, kubernetes.Interface, Service) (stopped bool, e Event, err error)) (Service, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operateTimeout)
	defer cancel()
	read := func(q querier) (Service, error) {
		svc, err := d.store.get(ctx, q, id)
		switch {
		case err != nil:
			return svc, err
		case svc.Deleting:
			return svc, ErrDeleting
		case svc.Latest != nil && !svc.Latest.Status.Done():
			return svc, ErrDeploying
		case svc.Live == nil:
			return svc, ErrNotDeployed
		case check != nil:
			return svc, check(svc)
		}
		return svc, nil
	}
	// It logs in before the transaction, whose own connection is all it has after: actions that held one each while they
	// waited for another could take them all
	svc, err := read(d.store.pool)
	if err != nil {
		return Service{}, err
	}
	refused := func(err error) error {
		return &ClusterError{reasonOf(err, "Velrod couldn't reach "+svc.Environment.ClusterName)}
	}
	cl, err := d.clusterOf(ctx, svc.Environment)
	if err != nil {
		return Service{}, refused(err)
	}
	if err := scope.Hold(ctx, d.store.pool, cl.ID); err != nil {
		return Service{}, err
	}
	conn, err := d.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return Service{}, refused(err)
	}
	defer conn.Close()

	tx, err := d.store.pool.Begin(ctx)
	if err != nil {
		return Service{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Locked from the cluster down, as deleting it locks them
	if err := scope.Hold(ctx, tx, cl.ID); err != nil {
		return Service{}, err
	}
	if err := d.store.lockService(ctx, tx, id); err != nil {
		return Service{}, err
	}
	if svc, err = read(tx); err != nil {
		return Service{}, err
	}
	stopped, e, err := act(ctx, conn.Clients, svc)
	if err != nil {
		return Service{}, refused(err)
	}
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	e.Actor, e.At = actor.From(ctx), d.now()
	if _, err := tx.Exec(ctx, `UPDATE service_settings SET stopped = $3, stopped_changed_at = $4
		WHERE service_id = $1 AND environment_id = $2 AND stopped <> $3`, id, svc.Environment.ID, stopped, e.At); err != nil {
		return Service{}, err
	}
	if err := record(ctx, tx, id, svc.Environment.ID, e); err != nil {
		return Service{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Service{}, err
	}
	return d.store.Get(ctx, id)
}

// ClusterError is an action on a service that its cluster refused, or that Velrod couldn't take there, with why.
type ClusterError struct{ Reason string }

func (e *ClusterError) Error() string { return e.Reason }

// scale sets how many replicas the service's Deployment runs, through its scale, as kubectl scale does.
func scale(ctx context.Context, c kubernetes.Interface, svc Service, replicas int) error {
	deployments := c.AppsV1().Deployments(svc.Environment.Namespace)
	s, err := deployments.GetScale(ctx, svc.Hostname, metav1.GetOptions{})
	if err != nil {
		return err
	}
	s.Spec.Replicas = int32(replicas)
	_, err = deployments.UpdateScale(ctx, svc.Hostname, s, metav1.UpdateOptions{FieldManager: scaleManager})
	return err
}

// Cancel cancels the release: one that's queued never runs, and one deploying stops at its next step, going back to
// the live release. ErrReleaseNotFound is an unknown release, and ErrReleaseDone one that's over.
func (s *Store) Cancel(ctx context.Context, id uuid.UUID) (Release, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Release{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockServiceOf(ctx, tx, id); err != nil {
		return Release{}, err
	}
	var serviceID, envID uuid.UUID
	var number int
	var status ReleaseStatus
	var began, putsBack bool
	err = tx.QueryRow(ctx, `SELECT service_id, environment_id, number, status, started_at IS NOT NULL, puts_back FROM releases WHERE id = $1 FOR UPDATE`, id).
		Scan(&serviceID, &envID, &number, &status, &began, &putsBack)
	if errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrReleaseNotFound
	}
	if err != nil {
		return Release{}, err
	}
	by, when := actor.From(ctx), "before it ran"
	if began {
		when = "while it waited for its cluster"
	}
	switch status {
	case ReleaseQueued:
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'cancelled', finished_at = now(), cancel_requested_at = now(),
			cancelled_by = $2, cancelled_by_name = NULLIF($3, '') WHERE id = $1`, id, by.ID, by.Name); err != nil {
			return Release{}, err
		}
		if err := record(ctx, tx, serviceID, envID, Event{Kind: EventDeployCancelled, Release: number, Actor: by,
			Message: fmt.Sprintf("Cancelled v%d %s.", number, when)}); err != nil {
			return Release{}, err
		}
		// Nothing else puts right what the release leaves behind, or puts back what it would have
		if putsBack {
			err = setAstray(ctx, tx, serviceID, envID, false)
		} else {
			err = s.settle(ctx, tx, serviceID, envID)
		}
		if err != nil {
			return Release{}, err
		}
	case ReleaseDeploying:
		if _, err := tx.Exec(ctx, `UPDATE releases SET cancel_requested_at = now(), cancelled_by = $2, cancelled_by_name = NULLIF($3, '')
			WHERE id = $1 AND cancel_requested_at IS NULL`, id, by.ID, by.Name); err != nil {
			return Release{}, err
		}
	default:
		return Release{}, ErrReleaseDone
	}
	if err := tx.Commit(ctx); err != nil {
		return Release{}, err
	}
	if status == ReleaseQueued {
		ReleaseLogs.Writer(ctx, s.pool, id)(uuid.Nil, runlog.Info, cancelledLine(by, when))
	}
	return s.Release(ctx, id)
}

// cancelled is a *cancelled once someone asked for the deploying release to be, or its service or project is being
// deleted, and nil until then.
func (s *Store) cancelled(ctx context.Context, id uuid.UUID) error {
	var c cancelled
	err := s.pool.QueryRow(ctx, `SELECT r.cancelled_by, coalesce(r.cancelled_by_name, ''), s.deleting OR p.deleting
		FROM releases r JOIN services s ON s.id = r.service_id JOIN projects p ON p.id = s.project_id
		WHERE r.id = $1 AND (r.cancel_requested_at IS NOT NULL OR s.deleting OR p.deleting)`, id).Scan(&c.by.ID, &c.by.Name, &c.deleting)
	if err != nil {
		// Not asked, or not known this time: the next step asks again
		return nil
	}
	return &c
}

func cancelledLine(by actor.Actor, when string) string {
	if by.Name == "" {
		return "Cancelled " + when + "."
	}
	return by.Name + " cancelled it " + when + "."
}
