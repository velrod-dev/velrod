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
	// resumed is whether an earlier try at the release began it
	resumed bool
	// preDeploy is how far earlier tries got with its pre-deploy command
	preDeploy preDeployed
	// problem is why its variables can't be filled in, which ends it, nil when they are
	problem *failure
	// absent are the services its variables refer to that have nothing deployed, by name
	absent []string
}

// preDeployed is how far earlier tries at a release got with its pre-deploy command.
type preDeployed struct {
	// state is empty until one ran it
	state preDeployState
	// since is when the last try wrote to the release's log once it had, from where the command's output goes on
	since time.Time
}

// preDeployState is what's recorded of a release's pre-deploy command.
type preDeployState string

const (
	preDeployStarted  preDeployState = "started"
	preDeployFinished preDeployState = "finished"
)

// waitingLine starts what a release's log says while it waits for its cluster, which isn't of a try at it.
const waitingLine = "Waiting for "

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

// begin starts deploying the release, once no other of its service deploys, or carries on with one an earlier try began,
// even one that went back to waiting for its cluster since. It returns errBusy while another deploys, scope's errors while
// the cluster is upgraded or rolled back, an *awaiting while services its variables refer to deploy, and errGone for a
// release that's over already, or that a newer one supersedes, which it marks so. Its variables are filled in from then on.
func (s *Store) begin(ctx context.Context, id uuid.UUID) (*run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var projectID, serviceID, envID, clusterID uuid.UUID
	var number int
	err = tx.QueryRow(ctx, `SELECT e.project_id, r.service_id, r.environment_id, e.cluster_id, r.number
		FROM releases r JOIN environments e ON e.id = r.environment_id WHERE r.id = $1`, id).Scan(&projectID, &serviceID, &envID, &clusterID, &number)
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
	r := &run{}
	if err := tx.QueryRow(ctx, `SELECT status, started_at IS NOT NULL, coalesce(pre_deploy, ''),
			(SELECT coalesce(max(created_at), now()) FROM release_logs WHERE run_id = $1 AND message NOT LIKE $2)
		FROM releases WHERE id = $1 FOR UPDATE`, id, waitingLine+"%").
		Scan(&status, &r.resumed, &r.preDeploy.state, &r.preDeploy.since); err != nil {
		return nil, err
	}
	if status.Done() {
		return nil, errGone
	}
	if r.preDeploy.state == "" {
		// All of what it prints is still to come, whatever its node's clock says
		r.preDeploy.since = time.Time{}
	}
	// skip ends the release before it runs, saying why in its log
	skip := func(as ReleaseStatus, why string) error {
		if _, err := tx.Exec(ctx, `UPDATE releases SET status = $2, finished_at = now() WHERE id = $1`, id, as); err != nil {
			return err
		}
		// An earlier try may have changed the cluster, with nothing else on its way to put that right
		if err := s.settle(ctx, tx, serviceID, envID); err != nil {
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
	case status == ReleaseDeploying:
		// A try that stopped began it, so nothing newer stands in its way
	case ran || queued && !deploying:
		return nil, skip(ReleaseSuperseded, "A newer release was asked for before this one ran, so Velrod deploys that one instead.")
	case deploying:
		return nil, errBusy
	}
	if err := s.fillIn(ctx, tx, r, projectID, id); err != nil {
		return nil, err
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
	has, err := s.releaseSecrets(ctx, s.pool, []uuid.UUID{id})
	return deployed{release: release, variables: has[id].variables, login: has[id].login}, err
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

// ran records how far the release's pre-deploy command got.
func (s *Store) ran(ctx context.Context, id uuid.UUID, state preDeployState) error {
	_, err := s.pool.Exec(ctx, `UPDATE releases SET pre_deploy = $2 WHERE id = $1`, id, state)
	return err
}

// stray records, as the release's deploy begins to change the cluster, that it may not have the live one any more.
func (s *Store) stray(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `WITH r AS (UPDATE releases SET applied = true WHERE id = $1 RETURNING service_id, environment_id)
		UPDATE service_settings st SET astray = true FROM r WHERE st.service_id = r.service_id AND st.environment_id = r.environment_id`, id)
	return err
}

// wait has a release that began, whose cluster doesn't take it, wait its turn again, so it holds up nothing meanwhile.
func (s *Store) wait(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE releases SET status = 'queued' WHERE id = $1 AND status = 'deploying'`, id)
	return err
}

// lastSaid is the last line of the release's log.
func (s *Store) lastSaid(ctx context.Context, id uuid.UUID) (line string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT coalesce((SELECT message FROM release_logs WHERE run_id = $1 ORDER BY id DESC LIMIT 1), '')`, id).Scan(&line)
	return line, err
}

// outcome is how a deploy ended: the node ports open once it had, which are of what's live then, and why that isn't the
// release, a *cancelled when someone cancelled it, nil when it is.
type outcome struct {
	nodePorts map[int]int
	err       error
	// unreached is whether its cluster never took it, as when it's out of reach
	unreached bool
	// settled is whether the cluster has what's live all the same, as it went back, or nothing, with none live
	settled bool
}

// lockServiceOf locks the row of the release's service in tx, before the release's own, as everything that locks both
// does.
func lockServiceOf(ctx context.Context, tx pgx.Tx, release uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM services WHERE id = (SELECT service_id FROM releases WHERE id = $1) FOR UPDATE`, release)
	return err
}

// finish records how the release's deploy ended: live, in place of the one that was, running the service if it was
// stopped, or failed, saying why, or cancelled. The event that says so goes in its service's feed. When it leaves the
// cluster without what's live, or with something of its own while nothing is, settling that is next.
func (s *Store) finish(ctx context.Context, id uuid.UUID, o outcome) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockServiceOf(ctx, tx, id); err != nil {
		return err
	}
	var serviceID, envID uuid.UUID
	var number, of int
	var putsBack bool
	var movedTo string
	var by actor.Actor
	if err := tx.QueryRow(ctx, `SELECT service_id, environment_id, number, requested_by, coalesce(requested_by_name, ''), puts_back,
			coalesce((SELECT number FROM releases o WHERE o.id = r.redeploy_of), 0),
			coalesce((SELECT n.name FROM nodes n WHERE n.id = r.move_to AND EXISTS (SELECT 1 FROM volumes v WHERE v.service_id = r.service_id AND v.node_id = n.id)), '')
		FROM releases r WHERE id = $1 FOR UPDATE`, id).Scan(&serviceID, &envID, &number, &by.ID, &by.Name, &putsBack, &of, &movedTo); err != nil {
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
			e.Message = fmt.Sprintf("Put v%d back, as v%d.", of, number)
		} else if _, err := tx.Exec(ctx, `UPDATE service_settings SET stopped = false WHERE service_id = $1 AND environment_id = $2`, serviceID, envID); err != nil {
			return err
		}
	}
	if movedTo != "" {
		e.Message += fmt.Sprintf(" Its data is on %s now.", movedTo)
	}
	if _, err := tx.Exec(ctx, `UPDATE releases SET status = $2, reason = $3, finished_at = now() WHERE id = $1`, id, status, reason); err != nil {
		return err
	}
	if status == ReleaseLive {
		if err := deleteOld(ctx, tx, serviceID, envID); err != nil {
			return err
		}
	}
	if len(o.nodePorts) > 0 {
		byName := map[string]int{}
		for port, node := range o.nodePorts {
			byName[strconv.Itoa(port)] = node
		}
		nodePorts, _ := json.Marshal(byName)
		if _, err := tx.Exec(ctx, `UPDATE releases SET node_ports = $3 WHERE status = 'live' AND service_id = $1 AND environment_id = $2`,
			serviceID, envID, nodePorts); err != nil {
			return err
		}
	}
	if err := record(ctx, tx, serviceID, envID, e); err != nil {
		return err
	}
	// One that puts what's live back goes on until it does, but for what trying again wouldn't change, or someone cancels
	if o.err == nil || o.settled || putsBack {
		if err := setAstray(ctx, tx, serviceID, envID, false); err != nil {
			return err
		}
	}
	if err := s.settle(ctx, tx, serviceID, envID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
