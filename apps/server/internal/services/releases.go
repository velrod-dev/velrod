package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		coalesce(r.requested_by_name, ''), r.cancelled_by, coalesce(r.cancelled_by_name, ''), r.created_at, r.started_at, r.finished_at, r.puts_back,
		mn.id, mn.name
	FROM releases r LEFT JOIN releases o ON o.id = r.redeploy_of LEFT JOIN nodes mn ON mn.id = r.move_to`

func scanRelease(row pgx.CollectableRow) (Release, error) {
	var r Release
	var settings, nodePorts []byte
	var to *uuid.UUID
	var toName *string
	err := row.Scan(&r.ID, &r.ServiceID, &r.Number, &r.Status, &settings, &r.Image, &r.Platforms, &r.User, &nodePorts, &r.Reason,
		&r.RedeployOf, &r.RedeployOfNumber, &r.RequestedBy.ID, &r.RequestedBy.Name, &r.CancelledBy.ID, &r.CancelledBy.Name, &r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.PutsBack, &to, &toName)
	if err != nil {
		return r, err
	}
	r.MoveTo = destination(to, toName)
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

// Deploy queues a release of each service, of what its draft has now, and returns them. ErrNotFound, ErrDeleting and
// ErrNoImage are about the first service that couldn't be deployed, and none is.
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
// of only that isn't the project's. One with no image yet is left out, unless only names it, which is ErrNoImage.
func (s *Store) DeployProject(ctx context.Context, projectID uuid.UUID, only []uuid.UUID) ([]Release, error) {
	list, err := s.listOf(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, svc := range list {
		if only == nil && svc.Staged && !svc.Deleting && svc.Settings.Image != "" || slices.Contains(only, svc.ID) {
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
// image it had, as when rolling back, and returns it. A bucket keeps the variables it runs with. ErrReleaseNotFound is an
// unknown release, and ErrVolumeGone one with a volume the service doesn't have any more.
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
	var settings []byte
	var has releaseSecrets
	var image string
	var platforms []string
	var imageUser *string
	// An earlier release runs where its volumes are now
	var moveTo *uuid.UUID
	if redeployOf == nil {
		var sealedLogin []byte
		if err := tx.QueryRow(ctx, `SELECT environment_id, settings, login, move_to FROM service_settings WHERE service_id = $1`, serviceID).
			Scan(&envID, &settings, &sealedLogin, &moveTo); err != nil {
			return Release{}, err
		}
		var draft Settings
		if err := json.Unmarshal(settings, &draft); err != nil {
			return Release{}, err
		} else if draft.Image == "" {
			return Release{}, ErrNoImage
		}
		vars, err := s.draftVariables(ctx, tx, []uuid.UUID{serviceID})
		if err != nil {
			return Release{}, err
		}
		if has.login, err = s.openLogin(serviceID, sealedLogin); err != nil {
			return Release{}, err
		}
		if has.written = vars[serviceID]; !refer(has.written) {
			has.variables = has.written
		}
	} else {
		if err := tx.QueryRow(ctx, `SELECT environment_id, settings, coalesce(image, ''), platforms, image_user FROM releases WHERE id = $1`, *redeployOf).
			Scan(&envID, &settings, &image, &platforms, &imageUser); errors.Is(err, pgx.ErrNoRows) {
			// Deleted since it was found
			return Release{}, ErrReleaseNotFound
		} else if err != nil {
			return Release{}, err
		}
		var was Settings
		if err := json.Unmarshal(settings, &was); err != nil {
			return Release{}, err
		}
		again, err := s.secretsAgain(ctx, tx, serviceID, *redeployOf, was)
		if err != nil {
			return Release{}, err
		}
		has = again
		if has, err := volumes.Has(ctx, tx, serviceID, was.Mounts.IDs()...); err != nil {
			return Release{}, err
		} else if !has {
			return Release{}, ErrVolumeGone
		}
	}
	var variables, written, login []byte
	if has.variables != nil {
		variables = s.sealAs(has.variables, releaseLabel(id, "variables"))
	}
	if refer(has.written) {
		written = s.sealAs(sealedDraft{has.written, has.taken}, releaseLabel(id, "draft-variables"))
	}
	if has.login != nil {
		login = s.sealAs(has.login, releaseLabel(id, "login"))
	}
	by := actor.From(ctx)
	_, err := tx.Exec(ctx, `INSERT INTO releases (id, service_id, environment_id, number, settings, variables, draft_variables, login, image, platforms,
			image_user, redeploy_of, requested_by, requested_by_name, move_to)
		SELECT $1, $2, $3, greatest(max(number), (SELECT deleted_number FROM service_settings WHERE service_id = $2 AND environment_id = $3)) + 1,
			$4, $5, $6, $7, NULLIF($8, ''), $9, $10, $11, $12, NULLIF($13, ''), $14
		FROM releases WHERE service_id = $2 AND environment_id = $3`,
		id, serviceID, envID, settings, variables, written, login, image, platforms, imageUser, redeployOf, by.ID, by.Name, moveTo)
	if err != nil {
		return Release{}, err
	}
	if err := s.enqueue(ctx, tx, DeployArgs{ReleaseID: id}); err != nil {
		return Release{}, err
	}
	return release(ctx, tx, id)
}

// secretsAgain is what a release of the service gets of the earlier one's secrets, which had the settings: all of them, but for
// a bucket, what it runs with now, if anything. Its key may be revoked since, which Garage wouldn't start with.
func (s *Store) secretsAgain(ctx context.Context, tx pgx.Tx, serviceID, earlier uuid.UUID, settings Settings) (releaseSecrets, error) {
	from := earlier
	if settings.Bucket() != nil {
		live, _, err := s.currentReleases(ctx, tx, []uuid.UUID{serviceID})
		if err != nil {
			return releaseSecrets{}, err
		}
		if r := live[serviceID]; r != nil {
			from = r.ID
		}
	}
	all, err := s.releaseSecrets(ctx, tx, []uuid.UUID{from})
	return all[from], err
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

// releaseSecrets are what a release keeps sealed.
type releaseSecrets struct {
	// variables are what its replicas get. When any refers to another, they're nil until its deploy begins
	variables map[string]string
	// written are its variables as the draft had them, references and all, and taken what each reference in them to something
	// outside the service came to, once they're filled in
	written map[string]string
	taken   map[string]string
	login   *images.Login
}

// sealedDraft is how written and taken are sealed.
type sealedDraft struct {
	Variables map[string]string `json:"variables"`
	Taken     map[string]string `json:"taken,omitempty"`
}

// releaseSecrets opens what the releases keep sealed, by release.
func (s *Store) releaseSecrets(ctx context.Context, q querier, ids []uuid.UUID) (map[uuid.UUID]releaseSecrets, error) {
	rows, _ := q.Query(ctx, `SELECT id, variables, draft_variables, login FROM releases WHERE id = ANY($1)`, ids)
	out := make(map[uuid.UUID]releaseSecrets, len(ids))
	var id uuid.UUID
	var variables, written, login []byte
	_, err := pgx.ForEachRow(rows, []any{&id, &variables, &written, &login}, func() error {
		var has releaseSecrets
		var draft sealedDraft
		if err := errors.Join(s.openAs(variables, releaseLabel(id, "variables"), &has.variables),
			s.openAs(written, releaseLabel(id, "draft-variables"), &draft),
			s.openAs(login, releaseLabel(id, "login"), &has.login)); err != nil {
			return err
		}
		if has.written, has.taken = draft.Variables, draft.Taken; written == nil {
			has.written = has.variables
		}
		out[id] = has
		return nil
	})
	return out, err
}

// standing is the release a service goes by: the one on its way, or else its live one, nil with neither.
func standing(live, latest *Release) *Release {
	if latest != nil && !latest.Status.Done() {
		return latest
	}
	return live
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

// release reads the release through q.
func release(ctx context.Context, q querier, id uuid.UUID) (Release, error) {
	rows, _ := q.Query(ctx, releaseColumns+` WHERE r.id = $1`, id)
	return pgx.CollectExactlyOneRow(rows, scanRelease)
}

// Release returns the release, or ErrReleaseNotFound.
func (s *Store) Release(ctx context.Context, id uuid.UUID) (Release, error) {
	r, err := release(ctx, s.pool, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrReleaseNotFound
	}
	return r, err
}

// KeptError means a release can't be deleted, with why, in a sentence.
type KeptError struct{ Reason string }

func (e *KeptError) Error() string { return e.Reason }

// DeleteRelease deletes an earlier release with its log. ErrReleaseNotFound is an unknown release, and a *KeptError one that
// stays: the live one, any while one is on its way, as that may go back or be put out of date by it, and with none live, the
// last that reached the cluster, by which Velrod knows there's something of the service to delete there.
func (s *Store) DeleteRelease(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockServiceOf(ctx, tx, id); err != nil {
			return err
		}
		var status ReleaseStatus
		var number, coming int
		var last bool
		err := tx.QueryRow(ctx, `SELECT status, number,
				coalesce((SELECT max(number) FROM releases o WHERE o.service_id = r.service_id AND o.environment_id = r.environment_id AND o.status IN ('queued', 'deploying')), 0),
				applied AND NOT EXISTS (SELECT 1 FROM releases o WHERE o.service_id = r.service_id AND o.environment_id = r.environment_id
					AND (o.status = 'live' OR o.applied AND o.number > r.number))
			FROM releases r WHERE id = $1`, id).Scan(&status, &number, &coming, &last)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrReleaseNotFound
		case err != nil:
			return err
		case status == ReleaseLive:
			return &KeptError{fmt.Sprintf("v%d is live, so it stays until another release takes its place.", number)}
		case coming > 0:
			return &KeptError{fmt.Sprintf("v%d is on its way. Releases can be deleted once it's over.", coming)}
		case last:
			return &KeptError{fmt.Sprintf("v%d is the last release that reached the cluster, which Velrod cleans up by, so it stays until another goes live.", number)}
		}
		_, err = tx.Exec(ctx, `WITH gone AS (DELETE FROM releases WHERE id = $1 RETURNING service_id, environment_id, number)
			UPDATE service_settings st SET deleted_number = greatest(st.deleted_number, gone.number) FROM gone
			WHERE st.service_id = gone.service_id AND st.environment_id = gone.environment_id`, id)
		return err
	})
}

// releasesKept is how many of the releases of a service that went live stay to go back to, the live one among them.
const releasesKept = 10

// deleteOld deletes the service's releases from before the last releasesKept that went live, however those ended, with their
// logs. Velrod's own copies of one, made to put it back, count for none.
func deleteOld(ctx context.Context, tx pgx.Tx, serviceID, envID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM releases WHERE service_id = $1 AND environment_id = $2 AND status NOT IN ('queued', 'deploying', 'live')
		AND number < (SELECT number FROM releases WHERE service_id = $1 AND environment_id = $2 AND status IN ('live', 'replaced') AND NOT puts_back
			ORDER BY number DESC OFFSET $3 LIMIT 1)`, serviceID, envID, releasesKept-1)
	return err
}

// Logs returns up to limit lines of the release's log, after the line with ID after.
func (s *Store) Logs(ctx context.Context, id uuid.UUID, after int64, limit int) ([]runlog.Line, error) {
	return ReleaseLogs.Read(ctx, s.pool, id, after, limit)
}
