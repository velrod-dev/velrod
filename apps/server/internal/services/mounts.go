package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

var (
	// ErrVolumeNotFound means the volume isn't one of the service's, or is being deleted.
	ErrVolumeNotFound = errors.New("the volume isn't one of the service's")
	// ErrVolumeGone means a release to deploy again mounts a volume the service doesn't have any more.
	ErrVolumeGone = errors.New("the release mounts a volume that was deleted")
)

// AddVolume gives the service the volume n asks for, mounted from its next deploy on, with one replica at most. Invalid input
// returns a *validation.Error, and a service being deleted ErrDeleting.
func (s *Store) AddVolume(ctx context.Context, id uuid.UUID, n volumes.New) (Service, error) {
	var errs validation.Errors
	if n = n.Normalize("", &errs); errs.Err() != nil {
		return Service{}, errs.Err()
	}
	return s.remount(ctx, id, func(tx pgx.Tx, settings *Settings) error {
		t := volumes.Taker{ID: id}
		if err := tx.QueryRow(ctx, `SELECT s.name, s.hostname, e.id, e.cluster_id FROM services s JOIN service_settings st ON st.service_id = s.id
			JOIN environments e ON e.id = st.environment_id WHERE s.id = $1`, id).Scan(&t.Name, &t.Hostname, &t.Environment, &t.Cluster); err != nil {
			return err
		}
		if len(t.Hostname) > maxHostname {
			errs.Add("path", "needs a service with a shorter address, which one added again under a shorter name has")
			return errs.Err()
		}
		if err := volumes.Add(ctx, tx, t, n, "", &errs); err != nil || errs.Err() != nil {
			return errors.Join(err, errs.Err())
		}
		return settings.mount(n.ID, n.Path)
	})
}

// Mount has the service mount one of its volumes at the path, from its next deploy on, whether it mounts it elsewhere now or
// not at all.
func (s *Store) Mount(ctx context.Context, id, volume uuid.UUID, path string) (Service, error) {
	path, problem := volumes.CleanPath(path)
	if problem != "" {
		return Service{}, pathError(problem)
	}
	return s.remount(ctx, id, func(tx pgx.Tx, settings *Settings) error {
		if has, err := volumes.Has(ctx, tx, id, volume); err != nil {
			return err
		} else if !has {
			return ErrVolumeNotFound
		}
		return settings.mount(volume, path)
	})
}

// Unmount has the service mount the volume no more, from its next deploy on. The volume stays, for the service to mount again.
func (s *Store) Unmount(ctx context.Context, id, volume uuid.UUID) (Service, error) {
	return s.remount(ctx, id, func(_ pgx.Tx, settings *Settings) error {
		left := settings.Mounts.Without(volume)
		if len(left) == len(settings.Mounts) {
			return ErrVolumeNotFound
		}
		settings.Mounts = left
		return nil
	})
}

// mount has the settings mount the volume at path, with one replica at most. A path it can't be at is a *validation.Error.
func (s *Settings) mount(volume uuid.UUID, path string) error {
	mounts, problem := s.Mounts.With(volume, path)
	if problem != "" {
		return pathError(problem)
	}
	s.Mounts, s.Replicas = mounts, min(s.Replicas, 1)
	return nil
}

// letGo waits until no replica of another service uses what the settings mount, as one of the service that had a volume before
// may still be stopping: on one node, Kubernetes would have both write to it.
func letGo(ctx context.Context, c kubernetes.Interface, t target, mounts volumes.Mounts, w waiter, log logf) error {
	claims := map[string]bool{}
	for _, id := range mounts.IDs() {
		claims[t.volumes[id].Claim] = true
	}
	if len(claims) == 0 {
		return nil
	}
	var since time.Time
	return w.until(ctx, func(ctx context.Context) (bool, error) {
		pods, err := c.CoreV1().Pods(t.namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceLabel})
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(pods.Items, func(p corev1.Pod) bool {
			over := p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
			return !over && p.Labels[serviceLabel] != t.service.String() && slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool {
				return v.PersistentVolumeClaim != nil && claims[v.PersistentVolumeClaim.ClaimName]
			})
		})
		switch {
		case i < 0:
			return true, nil
		case since.IsZero():
			since = w.now()
			log(runlog.Info, "Waiting for %s, of the service that had its volume before, to stop.", pods.Items[i].Name)
		case w.now().Sub(since) >= letGoTimeout:
			return false, &failure{fmt.Sprintf("%s, of the service that had its volume before, still hasn't stopped. Two at once could damage what's in it.", pods.Items[i].Name)}
		}
		return false, nil
	})
}

// pathError is the *validation.Error of a path a volume can't be at.
func pathError(problem string) error {
	var errs validation.Errors
	errs.Add("path", problem)
	return errs.Err()
}

// remount changes what the service's draft mounts, with its row locked.
func (s *Store) remount(ctx context.Context, id uuid.UUID, change func(pgx.Tx, *Settings) error) (Service, error) {
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var project uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT project_id FROM services WHERE id = $1`, id).Scan(&project); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if err := volumes.Hold(ctx, tx, project); err != nil {
			return err
		}
		if err := s.lockService(ctx, tx, id); err != nil {
			return err
		}
		settings, err := draftSettings(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := change(tx, &settings); err != nil {
			return err
		}
		return saveSettings(ctx, tx, id, settings)
	}); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}
