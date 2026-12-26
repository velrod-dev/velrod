package services

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
		m, err := volumes.Add(ctx, tx, t, n, "", &errs)
		if err != nil || errs.Err() != nil {
			return errors.Join(err, errs.Err())
		}
		settings.Mounts = append(settings.Mounts, m)
		settings.Replicas = min(settings.Replicas, 1)
		return nil
	})
}

// Mount has the service mount one of its volumes at the path, from its next deploy on, whether it mounts it elsewhere now or
// not at all.
func (s *Store) Mount(ctx context.Context, id, volume uuid.UUID, path string) (Service, error) {
	var errs validation.Errors
	at := volumes.New{Path: path}.Normalize("", &errs).Path
	if errs.Err() != nil {
		return Service{}, errs.Err()
	}
	return s.remount(ctx, id, func(tx pgx.Tx, settings *Settings) error {
		var has bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM volumes WHERE id = $1 AND service_id = $2 AND NOT deleting)`, volume, id).Scan(&has); err != nil {
			return err
		}
		if !has {
			return ErrVolumeNotFound
		}
		if i := slices.IndexFunc(settings.Mounts, func(m volumes.Mount) bool { return m.Volume == volume }); i >= 0 {
			settings.Mounts[i].Path = at
			return nil
		}
		settings.Mounts = append(settings.Mounts, volumes.Mount{Volume: volume, Path: at})
		settings.Replicas = min(settings.Replicas, 1)
		return nil
	})
}

// Unmount has the service mount the volume no more, from its next deploy on. The volume stays, for the service to mount again.
func (s *Store) Unmount(ctx context.Context, id, volume uuid.UUID) (Service, error) {
	return s.remount(ctx, id, func(_ pgx.Tx, settings *Settings) error {
		had := len(settings.Mounts)
		settings.Mounts = slices.DeleteFunc(settings.Mounts, func(m volumes.Mount) bool { return m.Volume == volume })
		if len(settings.Mounts) == had {
			return ErrVolumeNotFound
		}
		return nil
	})
}

// remount changes what the service's draft mounts, with its row locked. A path another volume has is a *validation.Error.
func (s *Store) remount(ctx context.Context, id uuid.UUID, change func(pgx.Tx, *Settings) error) (Service, error) {
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := volumes.Hold(ctx, tx, id); err != nil {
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
		if len(settings.Mounts) == 0 {
			settings.Mounts = nil
		}
		var errs validation.Errors
		for i, m := range settings.Mounts {
			if slices.ContainsFunc(settings.Mounts[:i], func(o volumes.Mount) bool { return o.Path == m.Path }) {
				errs.Add("path", "is where another of its volumes is")
			}
		}
		if len(settings.Mounts) > volumes.MaxMounts {
			errs.Add("path", fmt.Sprintf("is one more than the %d volumes a service can have", volumes.MaxMounts))
		}
		if err := errs.Err(); err != nil {
			return err
		}
		return saveSettings(ctx, tx, id, settings)
	}); err != nil {
		return Service{}, err
	}
	return s.Get(ctx, id)
}

// has reports whether the service still has each volume the settings mount.
func has(ctx context.Context, tx pgx.Tx, service uuid.UUID, s Settings) (bool, error) {
	ids := mounted(s)
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM volumes WHERE id = ANY($1) AND service_id = $2 AND NOT deleting`, ids, service).Scan(&n)
	return n == len(ids), err
}

// mounted are the volumes the settings mount.
func mounted(s Settings) []uuid.UUID {
	ids := make([]uuid.UUID, len(s.Mounts))
	for i, m := range s.Mounts {
		ids[i] = m.Volume
	}
	return ids
}
