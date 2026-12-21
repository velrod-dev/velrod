package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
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
}

// deployed is a release with its secrets open, as a deploy renders it.
type deployed struct {
	release   Release
	variables map[string]string
	login     *images.Login
}

// begin starts deploying the release, once no other of its service deploys: it returns errBusy while one does, and
// errGone for a release that's over already, or that a newer one supersedes, which it marks so.
func (s *Store) begin(ctx context.Context, id uuid.UUID) (*run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var serviceID, envID uuid.UUID
	var number int
	var status ReleaseStatus
	err = tx.QueryRow(ctx, `SELECT service_id, environment_id, number, status FROM releases WHERE id = $1 FOR UPDATE`, id).
		Scan(&serviceID, &envID, &number, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errGone
	}
	if err != nil {
		return nil, err
	}
	// Begins of one service take turns
	if _, err := tx.Exec(ctx, `SELECT 1 FROM services WHERE id = $1 FOR UPDATE`, serviceID); err != nil {
		return nil, err
	}
	if status != ReleaseQueued {
		return nil, errGone
	}
	// A newer release of any status was asked for later, so this one is out of date even if its job runs last
	var newer, deploying bool
	if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM releases WHERE service_id = $1 AND environment_id = $2 AND number > $3),
			EXISTS (SELECT 1 FROM releases WHERE service_id = $1 AND environment_id = $2 AND status = 'deploying')`,
		serviceID, envID, number).Scan(&newer, &deploying); err != nil {
		return nil, err
	}
	switch {
	case newer:
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'superseded', finished_at = now() WHERE id = $1`, id); err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		ReleaseLogs.Writer(ctx, s.pool, id)(uuid.Nil, runlog.Info, "A newer release was asked for before this one ran, so Velrod deploys that one instead.")
		return nil, errGone
	case deploying:
		return nil, errBusy
	}
	if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'deploying', started_at = now() WHERE id = $1`, id); err != nil {
		return nil, err
	}
	// A deploy runs the service, if it was stopped
	if _, err := tx.Exec(ctx, `UPDATE service_settings SET stopped = false WHERE service_id = $1 AND environment_id = $2`, serviceID, envID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	r := &run{}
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

// outcome is how a deploy ended: what it read of the image, the node ports it opened, why it failed, if it did, and
// who cancelled it, if someone did.
type outcome struct {
	image       images.Image
	read        bool
	nodePorts   map[int]int
	failure     string
	cancelled   bool
	cancelledBy actor.Actor
}

// finish records how the release's deploy ended: live, in place of the one that was, failed, saying why, or
// cancelled, with the event that says so in its service's feed.
func (s *Store) finish(ctx context.Context, id uuid.UUID, o outcome) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pinned, user *string
	var platforms []string
	if o.read {
		image := o.image.Pinned()
		pinned, user, platforms = &image, &o.image.User, o.image.Platforms
	}
	var nodePorts []byte
	if len(o.nodePorts) > 0 {
		byName := map[string]int{}
		for port, node := range o.nodePorts {
			byName[strconv.Itoa(port)] = node
		}
		nodePorts, _ = json.Marshal(byName)
	}
	if o.failure == "" && !o.cancelled {
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = 'replaced' WHERE status = 'live' AND id <> $1
			AND (service_id, environment_id) = (SELECT service_id, environment_id FROM releases WHERE id = $1)`, id); err != nil {
			return err
		}
	}
	status, reason := ReleaseLive, (*string)(nil)
	switch {
	case o.cancelled:
		status = ReleaseCancelled
	case o.failure != "":
		status, reason = ReleaseFailed, &o.failure
	}
	var serviceID, envID uuid.UUID
	var number int
	var requestedBy actor.Actor
	if err := tx.QueryRow(ctx, `UPDATE releases SET status = $2, reason = $3, finished_at = now(), image = coalesce($4, image),
			platforms = coalesce($5, platforms), image_user = coalesce($6, image_user), node_ports = coalesce($7, node_ports)
		WHERE id = $1 RETURNING service_id, environment_id, number, requested_by, coalesce(requested_by_name, '')`,
		id, status, reason, pinned, platforms, user, nodePorts).Scan(&serviceID, &envID, &number, &requestedBy.ID, &requestedBy.Name); err != nil {
		return err
	}
	e := Event{Kind: EventDeployed, Release: number, Actor: requestedBy, Message: fmt.Sprintf("Deployed v%d.", number)}
	switch status {
	case ReleaseCancelled:
		e = Event{Kind: EventDeployCancelled, Release: number, Actor: o.cancelledBy, Message: fmt.Sprintf("Cancelled v%d while it deployed.", number)}
	case ReleaseFailed:
		e = Event{Kind: EventDeployFailed, Release: number, Actor: requestedBy, Message: fmt.Sprintf("v%d failed: %s", number, o.failure)}
	}
	if err := record(ctx, tx, serviceID, envID, e); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
