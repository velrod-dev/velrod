package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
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

// MoveVolumes has the service's next deploy move its volumes on a node's disk to another node's, all of them, as a replica
// needs them on one. The node they're on has them stay. It returns volumes.ErrNotOnNode when none is on a node's disk.
func (s *Store) MoveVolumes(ctx context.Context, id, node uuid.UUID) (Service, error) {
	return s.change(ctx, id, func(tx pgx.Tx) error {
		var cluster uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT e.cluster_id FROM service_settings st JOIN environments e ON e.id = st.environment_id
			WHERE st.service_id = $1`, id).Scan(&cluster); err != nil {
			return err
		}
		var errs validation.Errors
		to, err := volumes.Direct(ctx, tx, id, cluster, node, &errs)
		if err := cmp.Or(err, errs.Err()); err != nil {
			return err
		}
		var move *Destination
		if to != nil {
			move = &Destination{Node: *to}
		}
		return saveMove(ctx, tx, id, move)
	})
}

// saveMove records the node the service's draft has its volumes move to, nil for them to stay.
func saveMove(ctx context.Context, tx pgx.Tx, id uuid.UUID, to *Destination) error {
	var node *uuid.UUID
	if to != nil {
		node = &to.Node
	}
	_, err := tx.Exec(ctx, `UPDATE service_settings SET move_to = $2, updated_at = now() WHERE service_id = $1`, id, node)
	return err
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
	return released(ctx, c, t.namespace, w, func(p corev1.Pod) bool {
		return p.Labels[serviceLabel] != t.service.String() && mountsAny(p, claims)
	}, func(name string) {
		log(runlog.Info, "Waiting for %s, of the service that had its volume before, to stop.", name)
	}, "%s, of the service that had its volume before, still hasn't stopped. Two at once could damage what's in it.")
}

// moveVolumes stops whatever uses the service's volumes on a node's disk, moves them to the node the release has them go to,
// and makes them ready for its replica there. Someone who cancels it, or its service's deletion, ends it part way, with the
// volumes where they were.
func (d *Deployer) moveVolumes(ctx context.Context, conn *kube.Conn, cl clusters.Cluster, t target, m volumes.Move, rel Release, log logf, stop func() error) error {
	claims := map[string]bool{}
	for _, v := range t.volumes {
		if v.NodeID != nil {
			claims[v.Claim] = true
		}
	}
	w := d.waiter(stop)
	log(runlog.Info, "Moving its data to %s.", rel.MoveTo.Name)
	if err := w.until(ctx, func(ctx context.Context) (bool, error) {
		err := scale(ctx, conn.Clients, statefulSets{}, t.namespace, t.hostname, 0)
		if k8serrors.IsNotFound(err) {
			return true, nil
		}
		return err == nil, err
	}); err != nil {
		return err
	}
	if err := released(ctx, conn.Clients, t.namespace, w, func(p corev1.Pod) bool { return mountsAny(p, claims) }, func(name string) {
		log(runlog.Info, "Stopping %s until its data is copied, so nothing changes meanwhile.", name)
	}, "%s still hasn't stopped, so what it writes could be missing from the copy."); err != nil {
		return err
	}
	moving, end := context.WithCancelCause(ctx)
	defer end(nil)
	go func() {
		for {
			select {
			case <-moving.Done():
				return
			case <-time.After(d.poll):
				if err := stop(); err != nil {
					end(err)
				}
			}
		}
	}()
	if err := d.volumes.Move(moving, cl, m, func(line string) { log(runlog.Info, "%s", line) }); err != nil {
		if c, ok := errors.AsType[*cancelled](context.Cause(moving)); ok {
			return c
		}
		return err
	}
	return d.makeVolumes(ctx, conn, cl, t, rel, log)
}

// mountsAny reports whether the Pod has one of the claims.
func mountsAny(p corev1.Pod, claims map[string]bool) bool {
	return slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool {
		return v.PersistentVolumeClaim != nil && claims[v.PersistentVolumeClaim.ClaimName]
	})
}

// released waits until none of the services' replicas that has picks runs any more, telling waiting the first it waits for.
// One that takes longer than letGoTimeout fails with late, which says so of its name.
func released(ctx context.Context, c kubernetes.Interface, namespace string, w waiter, has func(corev1.Pod) bool, waiting func(name string), late string) error {
	var since time.Time
	return w.until(ctx, func(ctx context.Context) (bool, error) {
		pods, err := c.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceLabel})
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(pods.Items, func(p corev1.Pod) bool {
			return p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed && has(p)
		})
		switch {
		case i < 0:
			return true, nil
		case since.IsZero():
			since = w.now()
			waiting(pods.Items[i].Name)
		case w.now().Sub(since) >= letGoTimeout:
			return false, &failure{fmt.Sprintf(late, pods.Items[i].Name)}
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
	return s.change(ctx, id, func(tx pgx.Tx) error {
		settings, err := draftSettings(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := change(tx, &settings); err != nil {
			return err
		}
		return saveSettings(ctx, tx, id, settings)
	})
}

// change changes something of the service's volumes in its draft, with its row locked, after its cluster.
func (s *Store) change(ctx context.Context, id uuid.UUID, change func(pgx.Tx) error) (Service, error) {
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
		return change(tx)
	}); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}
