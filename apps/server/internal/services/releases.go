package services

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// ErrReleaseNotFound means no release has the ID.
var ErrReleaseNotFound = errors.New("the release doesn't exist")

// ReleaseLogs is the table a release's log is kept in.
const ReleaseLogs runlog.Table = "release_logs"

// DeployArgs is the job that deploys a release.
type DeployArgs struct {
	ReleaseID uuid.UUID `json:"releaseId"`
}

func (DeployArgs) Kind() string { return "deploy_release" }

// InsertOpts gives a deploy two more tries after Velrod's own database failed it, or its worker went, each carrying on
// from the last. One that failed on its cluster says why and is over, and deploying again is a new release.
func (DeployArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3, Queue: jobs.Deploys}
}

// Done reports whether the release is over: live, failed, or never to run.
func (r ReleaseStatus) Done() bool { return r != ReleaseQueued && r != ReleaseDeploying }

const releaseColumns = `SELECT r.id, r.service_id, r.number, r.status, r.settings, coalesce(r.image, ''), coalesce(r.platforms, '{}'),
		coalesce(r.image_user, ''), r.node_ports, coalesce(r.reason, ''), r.redeploy_of, coalesce(o.number, 0), r.requested_by,
		coalesce(r.requested_by_name, ''), r.cancelled_by, coalesce(r.cancelled_by_name, ''), r.created_at, r.started_at, r.finished_at, r.puts_back
	FROM releases r LEFT JOIN releases o ON o.id = r.redeploy_of`

func scanRelease(row pgx.CollectableRow) (Release, error) {
	var r Release
	var settings, nodePorts []byte
	err := row.Scan(&r.ID, &r.ServiceID, &r.Number, &r.Status, &settings, &r.Image, &r.Platforms, &r.User, &nodePorts, &r.Reason,
		&r.RedeployOf, &r.RedeployOfNumber, &r.RequestedBy.ID, &r.RequestedBy.Name, &r.CancelledBy.ID, &r.CancelledBy.Name, &r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.PutsBack)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(settings, &r.Settings); err != nil {
		return r, err
	}
	if nodePorts != nil {
		var byName map[string]int
		if err := json.Unmarshal(nodePorts, &byName); err != nil {
			return r, err
		}
		r.NodePorts = map[int]int{}
		for port, node := range byName {
			n, _ := strconv.Atoi(port)
			r.NodePorts[n] = node
		}
	}
	return r, nil
}

// Deploy queues a release of each service, of what its draft has now, and returns them. ErrNotFound and ErrDeleting
// are about the first service that couldn't be deployed, and none is.
func (s *Store) Deploy(ctx context.Context, ids []uuid.UUID) ([]Release, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out := make([]Release, len(ids))
	for i, id := range ids {
		if err := s.lockService(ctx, tx, id); err != nil {
			return nil, err
		}
		if out[i], err = s.queue(ctx, tx, id, nil); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// DeployProject queues a release of each of the project's services whose draft has changes not deployed, or of each
// one only names when it's given, and returns them. ErrProjectNotFound is an unknown project, and ErrNotFound a service
// of only that isn't the project's.
func (s *Store) DeployProject(ctx context.Context, projectID uuid.UUID, only []uuid.UUID) ([]Release, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, projectID).Scan(&exists); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrProjectNotFound
	}
	list, err := s.List(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, svc := range list {
		if only == nil && svc.Staged && !svc.Deleting || slices.Contains(only, svc.ID) {
			ids = append(ids, svc.ID)
		}
	}
	for _, id := range only {
		if !slices.Contains(ids, id) {
			return nil, ErrNotFound
		}
	}
	return s.Deploy(ctx, ids)
}

// Redeploy queues a release of the service of an earlier one's settings, variables and login, pinned again to the
// image it had, as when rolling back, and returns it. ErrReleaseNotFound is an unknown release, and ErrVolumeGone one with a
// volume the service doesn't have any more.
func (s *Store) Redeploy(ctx context.Context, releaseID uuid.UUID) (Release, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Release{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var serviceID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT service_id FROM releases WHERE id = $1`, releaseID).Scan(&serviceID); errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrReleaseNotFound
	} else if err != nil {
		return Release{}, err
	}
	if err := s.lockService(ctx, tx, serviceID); err != nil {
		return Release{}, err
	}
	r, err := s.queue(ctx, tx, serviceID, &releaseID)
	if err != nil {
		return Release{}, err
	}
	return r, tx.Commit(ctx)
}

// queue makes the service's next release in tx, of its draft, or of the release redeployOf names with the image that read,
// and queues its deploy. The service's row is locked already.
func (s *Store) queue(ctx context.Context, tx pgx.Tx, serviceID uuid.UUID, redeployOf *uuid.UUID) (Release, error) {
	id := uuid.Must(uuid.NewV7())
	var envID uuid.UUID
	var settings, sealedLogin []byte
	var vars map[string]string
	var login *images.Login
	var image string
	var platforms []string
	var imageUser *string
	if redeployOf == nil {
		if err := tx.QueryRow(ctx, `SELECT environment_id, settings, login FROM service_settings WHERE service_id = $1`, serviceID).
			Scan(&envID, &settings, &sealedLogin); err != nil {
			return Release{}, err
		}
		var err error
		if vars, err = s.variablesIn(ctx, tx, serviceID); err != nil {
			return Release{}, err
		}
		if login, err = s.openLogin(serviceID, sealedLogin); err != nil {
			return Release{}, err
		}
	} else {
		var sealedVars []byte
		if err := tx.QueryRow(ctx, `SELECT environment_id, settings, variables, login, coalesce(image, ''), platforms, image_user
			FROM releases WHERE id = $1`, *redeployOf).
			Scan(&envID, &settings, &sealedVars, &sealedLogin, &image, &platforms, &imageUser); err != nil {
			return Release{}, err
		}
		var err error
		if vars, login, err = s.openRelease(*redeployOf, sealedVars, sealedLogin); err != nil {
			return Release{}, err
		}
		var was Settings
		if err := json.Unmarshal(settings, &was); err != nil {
			return Release{}, err
		}
		if has, err := volumes.Has(ctx, tx, serviceID, was.Mounts.IDs()...); err != nil {
			return Release{}, err
		} else if !has {
			return Release{}, ErrVolumeGone
		}
	}
	plainVars, _ := json.Marshal(vars)
	var loginSealed []byte
	if login != nil {
		plain, _ := json.Marshal(login)
		loginSealed = s.box.Seal(plain, releaseLabel(id, "login"))
	}
	by := actor.From(ctx)
	_, err := tx.Exec(ctx, `INSERT INTO releases (id, service_id, environment_id, number, settings, variables, login, image, platforms, image_user,
			redeploy_of, requested_by, requested_by_name)
		SELECT $1, $2, $3, coalesce(max(number), 0) + 1, $4, $5, $6, NULLIF($7, ''), $8, $9, $10, $11, NULLIF($12, '')
		FROM releases WHERE service_id = $2 AND environment_id = $3`,
		id, serviceID, envID, settings, s.box.Seal(plainVars, releaseLabel(id, "variables")), loginSealed, image, platforms, imageUser, redeployOf, by.ID, by.Name)
	if err != nil {
		return Release{}, err
	}
	if err := s.enqueue(ctx, tx, DeployArgs{ReleaseID: id}); err != nil {
		return Release{}, err
	}
	rows, _ := tx.Query(ctx, releaseColumns+` WHERE r.id = $1`, id)
	return pgx.CollectExactlyOneRow(rows, scanRelease)
}

// enqueue queues the job in tx.
func (s *Store) enqueue(ctx context.Context, tx pgx.Tx, args river.JobArgs) (err error) {
	client := s.jobs
	if client == nil {
		// The worker's store has none, as it's made before the client, which works the job this is part of
		if client, err = river.ClientFromContextSafely[pgx.Tx](ctx); err != nil {
			return err
		}
	}
	_, err = client.InsertTx(ctx, tx, args, nil)
	return err
}

// variablesIn is the service's draft variables, read in tx.
func (s *Store) variablesIn(ctx context.Context, tx pgx.Tx, serviceID uuid.UUID) (map[string]string, error) {
	rows, _ := tx.Query(ctx, `SELECT key, value FROM service_variables WHERE service_id = $1`, serviceID)
	vars := map[string]string{}
	var key string
	var sealed []byte
	_, err := pgx.ForEachRow(rows, []any{&key, &sealed}, func() error {
		plain, err := s.box.Open(sealed, variableLabel(serviceID, key))
		vars[key] = string(plain)
		return err
	})
	return vars, err
}

// openRelease opens a release's sealed variables and login.
func (s *Store) openRelease(id uuid.UUID, sealedVars, sealedLogin []byte) (map[string]string, *images.Login, error) {
	vars := map[string]string{}
	if sealedVars != nil {
		plain, err := s.box.Open(sealedVars, releaseLabel(id, "variables"))
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(plain, &vars); err != nil {
			return nil, nil, err
		}
	}
	login, err := openLoginAs(s.box, sealedLogin, releaseLabel(id, "login"))
	return vars, login, err
}

// releaseSecrets is the release's variables and login.
func (s *Store) releaseSecrets(ctx context.Context, id uuid.UUID) (map[string]string, *images.Login, error) {
	var sealedVars, sealedLogin []byte
	if err := s.pool.QueryRow(ctx, `SELECT variables, login FROM releases WHERE id = $1`, id).Scan(&sealedVars, &sealedLogin); err != nil {
		return nil, nil, err
	}
	return s.openRelease(id, sealedVars, sealedLogin)
}

// currentReleases are the services' live releases, and their latest, by service: the newest on its way, or else the
// newest of any status, so one cancelled before it ran doesn't hide one still deploying.
func (s *Store) currentReleases(ctx context.Context, q querier, ids []uuid.UUID) (live, latest map[uuid.UUID]*Release, err error) {
	rows, _ := q.Query(ctx, releaseColumns+` WHERE r.service_id = ANY($1) AND (r.status = 'live'
		OR r.id = (SELECT n.id FROM releases n WHERE n.service_id = r.service_id AND n.environment_id = r.environment_id
			ORDER BY n.status IN ('queued', 'deploying') DESC, n.number DESC LIMIT 1))`, ids)
	list, err := pgx.CollectRows(rows, scanRelease)
	if err != nil {
		return nil, nil, err
	}
	live, latest = map[uuid.UUID]*Release{}, map[uuid.UUID]*Release{}
	for i := range list {
		r := &list[i]
		if r.Status == ReleaseLive {
			live[r.ServiceID] = r
		}
		if l := latest[r.ServiceID]; l == nil || r.Number > l.Number {
			latest[r.ServiceID] = r
		}
	}
	return live, latest, nil
}

// statuses are what Velrod last read of the services' Deployments and Pods, by service.
func (s *Store) statuses(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]*Status, error) {
	rows, _ := q.Query(ctx, `SELECT service_id, desired, ready, updated, available, replicas, read_at FROM service_status WHERE service_id = ANY($1)`, ids)
	out := map[uuid.UUID]*Status{}
	var id uuid.UUID
	var replicas []byte
	var st Status
	_, err := pgx.ForEachRow(rows, []any{&id, &st.Desired, &st.Ready, &st.Updated, &st.Available, &replicas, &st.ReadAt}, func() error {
		status := st
		if err := json.Unmarshal(replicas, &status.Replicas); err != nil {
			return err
		}
		out[id] = &status
		return nil
	})
	return out, err
}

// Releases returns the service's releases, newest first, at most limit.
func (s *Store) Releases(ctx context.Context, serviceID uuid.UUID, limit int) ([]Release, error) {
	if _, err := s.Get(ctx, serviceID); err != nil {
		return nil, err
	}
	rows, _ := s.pool.Query(ctx, releaseColumns+` WHERE r.service_id = $1 ORDER BY r.number DESC LIMIT $2`, serviceID, limit)
	return pgx.CollectRows(rows, scanRelease)
}

// Release returns the release, or ErrReleaseNotFound.
func (s *Store) Release(ctx context.Context, id uuid.UUID) (Release, error) {
	rows, _ := s.pool.Query(ctx, releaseColumns+` WHERE r.id = $1`, id)
	r, err := pgx.CollectExactlyOneRow(rows, scanRelease)
	if errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrReleaseNotFound
	}
	return r, err
}

// Logs returns up to limit lines of the release's log, after the line with ID after.
func (s *Store) Logs(ctx context.Context, id uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	return ReleaseLogs.Read(ctx, s.pool, id, after, limit)
}
