package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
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
		return true, Event{Kind: EventStopped, Message: "Stopped it.", Release: svc.Live.Number}, scale(ctx, c, svc, 0)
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
// then records whether it's stopped and what happened. It returns ErrNotFound, ErrDeleting, ErrNotDeployed and
// ErrDeploying when it can't act, and check's error when the service isn't in a state to.
func (d *Deployer) operate(ctx context.Context, id uuid.UUID, check func(Service) error,
	act func(context.Context, kubernetes.Interface, Service) (stopped bool, e Event, err error)) (Service, error) {
	ctx, cancel := context.WithTimeout(ctx, operateTimeout)
	defer cancel()
	tx, err := d.store.pool.Begin(ctx)
	if err != nil {
		return Service{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := d.store.lockService(ctx, tx, id); err != nil {
		return Service{}, err
	}
	svc, err := d.store.Get(ctx, id)
	switch {
	case err != nil:
		return Service{}, err
	case svc.Latest != nil && !svc.Latest.Status.Done():
		return Service{}, ErrDeploying
	case svc.Live == nil:
		return Service{}, ErrNotDeployed
	}
	if check != nil {
		if err := check(svc); err != nil {
			return Service{}, err
		}
	}
	cl, err := d.clusters.Get(ctx, svc.Environment.ClusterID)
	if err != nil {
		return Service{}, err
	}
	if !projects.TakesProjects(cl) {
		return Service{}, &ClusterError{fmt.Sprintf("%s isn't set up any more, so nothing runs on it.", cl.Name)}
	}
	conn, err := d.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return Service{}, clusterError(cl.Name, err)
	}
	defer conn.Close()
	stopped, e, err := act(ctx, conn.Clients, svc)
	if err != nil {
		return Service{}, clusterError(cl.Name, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE service_settings SET stopped = $3 WHERE service_id = $1 AND environment_id = $2`,
		id, svc.Environment.ID, stopped); err != nil {
		return Service{}, err
	}
	e.Actor, e.At = actor.From(ctx), d.now()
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

func clusterError(cluster string, err error) *ClusterError {
	if e, ok := errors.AsType[*kube.LoginError](err); ok {
		return &ClusterError{e.Reason}
	}
	if status, ok := errors.AsType[*k8serrors.StatusError](err); ok {
		return &ClusterError{"Kubernetes refused it: " + prose.EndSentence(status.ErrStatus.Message)}
	}
	return &ClusterError{fmt.Sprintf("Velrod couldn't reach %s: %s", cluster, prose.Sentence(err))}
}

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
	var serviceID, envID uuid.UUID
	var number int
	var status ReleaseStatus
	err = tx.QueryRow(ctx, `SELECT service_id, environment_id, number, status FROM releases WHERE id = $1 FOR UPDATE`, id).
		Scan(&serviceID, &envID, &number, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrReleaseNotFound
	}
	if err != nil {
		return Release{}, err
	}
	by := actor.From(ctx)
	switch status {
	case ReleaseQueued:
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'cancelled', finished_at = now(), cancel_requested_at = now(),
			cancelled_by = $2, cancelled_by_name = NULLIF($3, '') WHERE id = $1`, id, by.ID, by.Name); err != nil {
			return Release{}, err
		}
		if err := record(ctx, tx, serviceID, envID, Event{Kind: EventDeployCancelled, Release: number, Actor: by,
			Message: fmt.Sprintf("Cancelled v%d before it ran.", number)}); err != nil {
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
		ReleaseLogs.Writer(ctx, s.pool, id)(uuid.Nil, runlog.Info, cancelledLine(by, "before it ran"))
	}
	return s.Release(ctx, id)
}

// cancelledBy is who cancelled the deploying release, once someone has.
func (s *Store) cancelledBy(ctx context.Context, id uuid.UUID) (actor.Actor, bool) {
	var by actor.Actor
	var requested bool
	err := s.pool.QueryRow(ctx, `SELECT cancel_requested_at IS NOT NULL, cancelled_by, coalesce(cancelled_by_name, '') FROM releases WHERE id = $1`, id).
		Scan(&requested, &by.ID, &by.Name)
	return by, err == nil && requested
}

func cancelledLine(by actor.Actor, when string) string {
	if by.Name == "" {
		return "Cancelled " + when + "."
	}
	return by.Name + " cancelled it " + when + "."
}
