package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

var (
	// errGone means the release won't run: it's over already, or a newer one superseded it.
	errGone = errors.New("the release isn't queued")
	// errBusy means another release of the service is deploying, which this one waits for.
	errBusy = errors.New("another release of the service is deploying")
)

// run is a release being deployed, with what it deploys and the live release a failure rolls back to.
type run struct {
	release  Release
	service  Service
	deployed deployed
	previous *deployed
	// resumed is whether an earlier try at the release began it, and since when that last wrote to its log
	resumed bool
	since   time.Time
}

// deployed is a release with its secrets open, as a deploy renders it.
type deployed struct {
	release   Release
	variables map[string]string
	login     *images.Login
}

// spec is what the release renders from.
func (d deployed) spec() spec {
	return spec{number: d.release.Number, settings: d.release.Settings, image: d.release.Image, user: d.release.User,
		variables: d.variables, login: d.login}
}

// begin starts deploying the release, once no other of its service deploys, or carries on with one an earlier try began.
// It returns errBusy while another deploys, scope's errors while the cluster is upgraded or rolled back, and errGone for
// a release that's over already, or that a newer one supersedes, which it marks so.
func (s *Store) begin(ctx context.Context, id uuid.UUID) (*run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var serviceID, envID, clusterID uuid.UUID
	var number int
	err = tx.QueryRow(ctx, `SELECT r.service_id, r.environment_id, e.cluster_id, r.number
		FROM releases r JOIN environments e ON e.id = r.environment_id WHERE r.id = $1`, id).Scan(&serviceID, &envID, &clusterID, &number)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errGone
	}
	if err != nil {
		return nil, err
	}
	// Locked from the cluster down, as deleting it locks them
	if err := scope.Hold(ctx, tx, clusterID); errors.Is(err, scope.ErrClusterNotFound) {
		return nil, errGone
	} else if err != nil {
		return nil, err
	}
	// Begins of one service take turns, and with deletions of it and its project, which wait for a deploy that began
	var deleting bool
	if err := tx.QueryRow(ctx, `SELECT s.deleting OR p.deleting FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.id = $1 FOR UPDATE OF s FOR SHARE OF p`, serviceID).Scan(&deleting); err != nil {
		return nil, err
	}
	var status ReleaseStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM releases WHERE id = $1 FOR UPDATE`, id).Scan(&status); err != nil {
		return nil, err
	}
	if status.Done() {
		return nil, errGone
	}
	r := &run{resumed: status == ReleaseDeploying}
	// skip ends the release before it runs, saying why in its log
	skip := func(as ReleaseStatus, why string) error {
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = $2, finished_at = now() WHERE id = $1`, id, as); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		ReleaseLogs.Writer(ctx, s.pool, id)(uuid.Nil, runlog.Info, why)
		return errGone
	}
	if deleting {
		return nil, skip(ReleaseCancelled, deletingLine)
	}
	// A newer release that ran puts this one out of date, even if its job runs last. One still queued does once either
	// could run, as it may be cancelled until then, which leaves this one to deploy
	var ran, queued, deploying bool
	if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM releases WHERE service_id = $1 AND environment_id = $2 AND number > $3 AND started_at IS NOT NULL),
			EXISTS (SELECT 1 FROM releases WHERE service_id = $1 AND environment_id = $2 AND number > $3 AND status = 'queued'),
			EXISTS (SELECT 1 FROM releases WHERE service_id = $1 AND environment_id = $2 AND status = 'deploying')`,
		serviceID, envID, number).Scan(&ran, &queued, &deploying); err != nil {
		return nil, err
	}
	switch {
	case r.resumed:
		// Begun already, so nothing newer stands in its way
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(created_at), now()) FROM release_logs WHERE run_id = $1`, id).Scan(&r.since); err != nil {
			return nil, err
		}
	case ran || queued && !deploying:
		return nil, skip(ReleaseSuperseded, "A newer release was asked for before this one ran, so Velrod deploys that one instead.")
	case deploying:
		return nil, errBusy
	}
	if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'deploying', started_at = coalesce(started_at, now()) WHERE id = $1`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	if r.service, err = s.Get(ctx, serviceID); err != nil {
		return nil, err
	}
	if r.deployed, err = s.opened(ctx, id); err != nil {
		return nil, err
	}
	r.release = r.deployed.release
	if live := r.service.Live; live != nil {
		previous, err := s.opened(ctx, live.ID)
		if err != nil {
			return nil, err
		}
		r.previous = &previous
	}
	return r, nil
}

// opened is the release with its secrets open.
func (s *Store) opened(ctx context.Context, id uuid.UUID) (deployed, error) {
	release, err := s.Release(ctx, id)
	if err != nil {
		return deployed{}, err
	}
	vars, login, err := s.releaseSecrets(ctx, id)
	return deployed{release: release, variables: vars, login: login}, err
}

// pin records what the deploy read of the release's image, so a later try at it, and each redeploy, runs the same one.
func (s *Store) pin(ctx context.Context, id uuid.UUID, img images.Image) error {
	_, err := s.pool.Exec(ctx, `UPDATE releases SET image = $2, platforms = $3, image_user = $4 WHERE id = $1`, id, img.Pinned(), img.Platforms, img.User)
	return err
}

// failing records why the release's deploy failed before it goes back, so a later try only goes back.
func (s *Store) failing(ctx context.Context, id uuid.UUID, reason string) error {
	_, err := s.pool.Exec(ctx, `UPDATE releases SET reason = $2 WHERE id = $1`, id, reason)
	return err
}

// outcome is how a deploy ended: whether it began to change the cluster, the node ports it opened, and why it isn't
// live, a *cancelled when someone cancelled it, nil when it is.
type outcome struct {
	begun     bool
	nodePorts map[int]int
	err       error
}

// finish records how the release's deploy ended: live, in place of the one that was, running the service if it was
// stopped, or failed, saying why, or cancelled. The event that says so goes in its service's feed.
func (s *Store) finish(ctx context.Context, id uuid.UUID, o outcome) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var serviceID, envID uuid.UUID
	var number, of int
	var putsBack bool
	var by actor.Actor
	if err := tx.QueryRow(ctx, `SELECT service_id, environment_id, number, requested_by, coalesce(requested_by_name, ''), puts_back,
			coalesce((SELECT number FROM releases o WHERE o.id = r.redeploy_of), 0)
		FROM releases r WHERE id = $1 FOR UPDATE`, id).Scan(&serviceID, &envID, &number, &by.ID, &by.Name, &putsBack, &of); err != nil {
		return err
	}
	var status ReleaseStatus
	var reason *string
	e := Event{Release: number, Actor: by}
	c, wasCancelled := errors.AsType[*cancelled](o.err)
	switch {
	case wasCancelled:
		status = ReleaseCancelled
		e.Kind, e.Actor, e.Message = EventDeployCancelled, c.by, fmt.Sprintf("Cancelled v%d while it deployed.", number)
	case o.err != nil:
		why := reasonOf(o.err, deployFailed)
		status, reason = ReleaseFailed, &why
		e.Kind, e.Message = EventDeployFailed, fmt.Sprintf("v%d failed: %s", number, why)
	default:
		status = ReleaseLive
		e.Kind, e.Message = EventDeployed, fmt.Sprintf("Deployed v%d.", number)
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'replaced' WHERE status = 'live' AND service_id = $1 AND environment_id = $2`,
			serviceID, envID); err != nil {
			return err
		}
		if putsBack {
			e.Message = fmt.Sprintf("Put v%d back, as v%d, after the cluster's upgrade was rolled back.", of, number)
		} else if _, err := tx.Exec(ctx, `UPDATE service_settings SET stopped = false WHERE service_id = $1 AND environment_id = $2`, serviceID, envID); err != nil {
			return err
		}
	}
	var nodePorts []byte
	if len(o.nodePorts) > 0 {
		byName := map[string]int{}
		for port, node := range o.nodePorts {
			byName[strconv.Itoa(port)] = node
		}
		nodePorts, _ = json.Marshal(byName)
	}
	if _, err := tx.Exec(ctx, `UPDATE releases SET status = $2, reason = $3, finished_at = now(), node_ports = coalesce($4, node_ports)
		WHERE id = $1`, id, status, reason, nodePorts); err != nil {
		return err
	}
	if err := record(ctx, tx, serviceID, envID, e); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
