package services

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
)

// DeleteArgs is the job that deletes a service's objects in its cluster, and then the service.
type DeleteArgs struct {
	ServiceID uuid.UUID `json:"serviceId"`
}

func (DeleteArgs) Kind() string { return "delete_service" }

// Delete queues the deletion of the service's objects in its cluster, after which the service goes, and returns it as
// it's being deleted. ErrNotFound is an unknown service; asked again while it's under way, it changes nothing.
func (s *Store) Delete(ctx context.Context, id uuid.UUID) (Service, error) {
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
// tries again later.
type DeleteWorker struct {
	river.WorkerDefaults[DeleteArgs]
	deployer *Deployer
}

// NewDeleteWorker returns a DeleteWorker that deletes as d.
func NewDeleteWorker(d *Deployer) *DeleteWorker { return &DeleteWorker{deployer: d} }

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
	cl, err := d.clusters.Get(ctx, svc.Environment.ClusterID)
	switch {
	case errors.Is(err, clusters.ErrNotFound):
		return nil
	case err != nil:
		return err
	case projects.TakesProjects(cl):
		if err := d.deleteObjects(ctx, cl, svc); err != nil {
			d.store.failedDeleting(ctx, id, reasonOf(err)+" Velrod will try again.")
			return err
		}
	}
	// A cluster rolled back has no objects left to delete
	return d.store.forget(ctx, id)
}

// deleteObjects deletes every object Velrod made for the service, its Deployment first, so its replicas stop.
func (d *Deployer) deleteObjects(ctx context.Context, cl clusters.Cluster, svc Service) error {
	conn, err := d.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return err
	}
	defer conn.Close()
	ns := svc.Environment.Namespace
	err = conn.Clients.AppsV1().Deployments(ns).Delete(ctx, svc.Hostname, metav1.DeleteOptions{})
	if err != nil && !k8serrors.IsNotFound(err) {
		return err
	}
	return deleteObjects(ctx, conn.Clients, ns, svc.ID, func(string, string) bool { return true })
}

// failedDeleting records why deleting the service's objects failed, for the next try to clear or replace.
func (s *Store) failedDeleting(ctx context.Context, id uuid.UUID, problem string) {
	if _, err := s.pool.Exec(context.WithoutCancel(ctx), `UPDATE services SET problem = $2 WHERE id = $1`, id, problem); err != nil {
		slog.Warn("couldn't record why deleting a service failed", "service", id, "err", err)
	}
}

// forget deletes the service from Velrod, with its settings, variables, releases and status.
func (s *Store) forget(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM services WHERE id = $1`, id)
	return err
}
