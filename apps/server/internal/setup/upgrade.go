package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// upgradeStages is every stage a node goes through in an upgrade, by its role, in the order kubeadm's upgrade docs
// give: each node backed up first, then the control plane with kubeadm upgrade apply, each worker with kubeadm upgrade
// node, and each node's kubelet last, drained (kubernetes.io/docs/tasks/administer-cluster/kubeadm/kubeadm-upgrade,
// checked 2026-12-11).
var upgradeStages = map[nodes.Role][]string{
	nodes.RoleControlPlane: {StageBackup, StageUpgradeControlPlane, StageKubelet},
	nodes.RoleWorker:       {StageBackup, StageUpgradeNode, StageKubelet},
}

// UpgradeRun is an upgrade of a cluster's Kubernetes, a setup run of its own kind.
type UpgradeRun struct {
	Run
	// From and To are the releases it upgrades from and to, like 1.37.3 and 1.37.4
	From, To string
	Mode     UpgradeMode
	// BackupKept is whether its backup is still on the nodes, which rolling it back restores
	BackupKept bool
}

var (
	// ErrUpToDate means the cluster runs the release an upgrade would go to already.
	ErrUpToDate = errors.New("the cluster is up to date")
	// ErrRollbackUnfinished means rolling the latest upgrade back failed part way, leaving nodes at either release,
	// which another rollback carries on from.
	ErrRollbackUnfinished = errors.New("rolling the upgrade back failed part way")
)

// UpgradeBlockedError says what keeps an upgrade from starting, as its plan does.
type UpgradeBlockedError struct {
	Problems []string
}

func (e *UpgradeBlockedError) Error() string { return strings.Join(e.Problems, " ") }

// UpgradeArgs is the job that works one upgrade.
type UpgradeArgs struct {
	RunID uuid.UUID `json:"runId"`
	// Workers and Mode bound how long it can take: its workers go one at a time, or all at once
	Workers int         `json:"workers"`
	Mode    UpgradeMode `json:"mode"`
}

func (UpgradeArgs) Kind() string { return "upgrade" }

// InsertOpts gives a run two more tries after a database error, from where the last left off, as a setup's does.
func (UpgradeArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// Start queues an upgrade of the cluster's Kubernetes, its workers going in mode. After an upgrade that failed, it
// carries on from where that stopped, to the same release. Otherwise it reads the cluster's plan first and upgrades to
// its target, returning an *UpgradeBlockedError with the plan's problems, or ErrUpToDate. Carrying on returns a
// *AddedSinceError for nodes added since the upgrade began. It returns
// ErrRollbackUnfinished after a rollback of the upgrade failed part way, ErrClusterNotFound for an unknown cluster,
// and scope's busy errors while anything of the cluster's waits or runs, or a service on it is being deployed.
func (u *Upgrades) Start(ctx context.Context, clusterID uuid.UUID, mode UpgradeMode) (UpgradeRun, error) {
	if unfinished, err := u.store.rollbackFailed(ctx, u.store.pool, clusterID); err != nil {
		return UpgradeRun{}, err
	} else if unfinished {
		return UpgradeRun{}, ErrRollbackUnfinished
	}
	failed, err := u.store.failedUpgrade(ctx, u.store.pool, clusterID)
	if err != nil {
		return UpgradeRun{}, err
	}
	from, to := failed.From, failed.To
	if failed.ID == uuid.Nil {
		// Read before the lock, which a plan's minute of reading would hold up every other start for
		plan, err := u.Plan(ctx, clusterID)
		switch {
		case err != nil:
			return UpgradeRun{}, err
		case len(plan.Problems) > 0:
			return UpgradeRun{}, &UpgradeBlockedError{Problems: plan.Problems}
		case plan.Target == "":
			return UpgradeRun{}, ErrUpToDate
		}
		from, to = plan.Release, plan.Target
	}

	tx, err := u.store.pool.Begin(ctx)
	if err != nil {
		return UpgradeRun{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, busy, err := scope.LockCluster(ctx, tx, clusterID)
	if err != nil {
		return UpgradeRun{}, err
	}
	if err := cmp.Or(busy.Err(), scope.Deploying(ctx, tx, clusterID)); err != nil {
		return UpgradeRun{}, err
	}
	if unfinished, err := u.store.rollbackFailed(ctx, tx, clusterID); err != nil {
		return UpgradeRun{}, err
	} else if unfinished {
		return UpgradeRun{}, ErrRollbackUnfinished
	}
	// What was read before the lock still holds: no upgrade started, or failed, since
	if latest, err := u.store.failedUpgrade(ctx, tx, clusterID); err != nil {
		return UpgradeRun{}, err
	} else if latest.ID != failed.ID {
		return UpgradeRun{}, scope.ErrUpgrading
	}
	// Carried on, the upgrade covers only the nodes it began with
	if failed.ID != uuid.Nil {
		if err := addedSince(ctx, tx, clusterID, failed.ID); err != nil {
			return UpgradeRun{}, err
		}
	}

	var runID uuid.UUID
	by := actor.From(ctx)
	// An account removed by now records no ID, and keeps its name
	err = tx.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode, requested_by, requested_by_name)
		VALUES ($1, 'upgrade', $2, $3, $4, (SELECT id FROM users WHERE id = $5), NULLIF($6, '')) RETURNING id`, clusterID, from, to, mode, by.ID, by.Name).Scan(&runID)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "setup_runs_one_active" {
		return UpgradeRun{}, scope.ErrUpgrading
	}
	if err != nil {
		return UpgradeRun{}, err
	}
	if failed.ID != uuid.Nil {
		if err := takeOver(ctx, tx, failed.ID, runID); err != nil {
			return UpgradeRun{}, err
		}
	}
	if err := insertStages(ctx, tx, runID, clusterID, upgradeStages); err != nil {
		return UpgradeRun{}, err
	}
	var workers int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE cluster_id = $1 AND role = 'worker'`, clusterID).Scan(&workers); err != nil {
		return UpgradeRun{}, err
	}
	if _, err := u.store.jobs.InsertTx(ctx, tx, UpgradeArgs{RunID: runID, Workers: workers, Mode: mode}, nil); err != nil {
		return UpgradeRun{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return UpgradeRun{}, err
	}
	return u.store.upgrade(ctx, `id = $1`, runID)
}

// Latest returns the cluster's most recent upgrade with its stages, or ErrNoRun.
func (u *Upgrades) Latest(ctx context.Context, clusterID uuid.UUID) (UpgradeRun, error) {
	return u.store.latestUpgrade(ctx, clusterID)
}

// latestUpgradeID is the ID of the cluster $1's latest upgrade, in SQL: the one upgrade that can be carried on or
// rolled back.
const latestUpgradeID = `(SELECT id FROM setup_runs WHERE cluster_id = $1 AND kind = 'upgrade' ORDER BY created_at DESC, id DESC LIMIT 1)`

func (s *Store) latestUpgrade(ctx context.Context, clusterID uuid.UUID) (UpgradeRun, error) {
	return s.upgrade(ctx, `id = `+latestUpgradeID, clusterID)
}

// backupReplaced is whether a later upgrade of the upgrade r's cluster, rolled back since, replaced r's backup, in SQL:
// only the latest upgrade keeps one.
const backupReplaced = `EXISTS (SELECT 1 FROM rollbacks b WHERE b.cluster_id = r.cluster_id AND b.step = 'upgrade' AND b.status = 'done'
	AND b.created_at > r.created_at)`

const upgradeColumns = runColumns + `, from_release, to_release, mode, NOT ` + backupReplaced

// upgrade reads the upgrade r where says, with its stages, or ErrNoRun.
func (s *Store) upgrade(ctx context.Context, where string, arg any) (UpgradeRun, error) {
	var r UpgradeRun
	var started, finished *time.Time
	err := s.pool.QueryRow(ctx, `SELECT `+upgradeColumns+` FROM setup_runs r WHERE kind = 'upgrade' AND `+where, arg).
		Scan(&r.ID, &r.ClusterID, &r.NodeID, &r.Status, &r.Error, &r.CreatedAt, &started, &finished, &r.RequestedBy.ID, &r.RequestedBy.Name,
			&r.From, &r.To, &r.Mode, &r.BackupKept)
	if errors.Is(err, pgx.ErrNoRows) {
		return UpgradeRun{}, ErrNoRun
	}
	if err != nil {
		return UpgradeRun{}, err
	}
	r.StartedAt, r.FinishedAt = deref(started), deref(finished)
	r.Run, err = s.withStages(ctx, r.Run)
	return r, err
}

// querier is a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// failedUpgrade is the cluster's latest upgrade if it failed, which another upgrade picks up from where it stopped;
// its ID is nil otherwise.
func (s *Store) failedUpgrade(ctx context.Context, q querier, clusterID uuid.UUID) (UpgradeRun, error) {
	var r UpgradeRun
	err := q.QueryRow(ctx, `SELECT id, from_release, to_release FROM setup_runs WHERE id = `+latestUpgradeID+` AND status = 'failed'`, clusterID).
		Scan(&r.ID, &r.From, &r.To)
	if errors.Is(err, pgx.ErrNoRows) {
		return UpgradeRun{}, nil
	}
	return r, err
}

// rollbackFailed is whether the latest rollback of the cluster's latest upgrade failed part way.
func (s *Store) rollbackFailed(ctx context.Context, q querier, clusterID uuid.UUID) (bool, error) {
	var failed bool
	err := q.QueryRow(ctx, `SELECT coalesce((SELECT b.status = 'failed' FROM rollbacks b WHERE b.cluster_id = $1 AND b.step = 'upgrade'
		AND b.created_at > (SELECT created_at FROM setup_runs WHERE id = `+latestUpgradeID+`)
		ORDER BY b.created_at DESC, b.id DESC LIMIT 1), false)`, clusterID).Scan(&failed)
	return failed, err
}

// beginUpgrade marks the upgrade as running and returns it, without its stages, or errRunGone.
func (s *Store) beginUpgrade(ctx context.Context, runID uuid.UUID) (UpgradeRun, error) {
	var r UpgradeRun
	err := s.pool.QueryRow(ctx, `UPDATE setup_runs SET status = 'running', started_at = coalesce(started_at, now())
		WHERE id = $1 RETURNING id, cluster_id, from_release, to_release, mode`, runID).Scan(&r.ID, &r.ClusterID, &r.From, &r.To, &r.Mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return UpgradeRun{}, errRunGone
	}
	return r, err
}

// recordRelease makes the cluster's Kubernetes version the minor version its control plane runs, once the upgrade
// upgraded it: workers that join later, and their CRI-O, follow it.
func (s *Store) recordRelease(ctx context.Context, r UpgradeRun) error {
	_, err := s.pool.Exec(ctx, `UPDATE clusters SET kubernetes_version = $2 WHERE id = $1 AND EXISTS (
			SELECT 1 FROM setup_stages WHERE run_id = $3 AND stage = $4 AND status = 'done')`,
		r.ClusterID, minorOf(r.To), r.ID, StageUpgradeControlPlane)
	return err
}

// upgradeProblem says, when the cluster's latest upgrade failed, how to go on from there, which a new one can't start
// beside.
func upgradeProblem(failed UpgradeRun) string {
	return fmt.Sprintf("The upgrade to Kubernetes %s stopped part way. Start it again to carry on from where it stopped, or roll it back.", failed.To)
}
