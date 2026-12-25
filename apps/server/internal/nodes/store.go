package nodes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

var (
	// ErrNameTaken means another node in the same cluster already has the submitted name.
	ErrNameTaken = errors.New("a node with this name already exists in the cluster")
	// ErrAddressTaken means another node, in any cluster, already uses the submitted address and port.
	ErrAddressTaken = errors.New("a node at this address and SSH port already exists")
	// ErrClusterNotFound means the submitted cluster doesn't exist.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrSetupUnfinished means the cluster's setup is under way, failed or was rolled back part way: a worker added now
	// would be part of neither the setup nor a cluster that's set up.
	ErrSetupUnfinished = errors.New("the cluster's setup hasn't finished")
	// ErrNotFound means no node has the ID.
	ErrNotFound = errors.New("the node doesn't exist")
)

// ClusterConnected is SQL that's true when the cluster whose ID is the column given is one Velrod connected, set up by
// someone else, rather than created.
func ClusterConnected(id string) string {
	return `EXISTS (SELECT 1 FROM nodes cn WHERE cn.cluster_id = ` + id + ` AND cn.connected)`
}

// ClusterSetUp is SQL that's true once the cluster whose ID is the column given is set up: connected, as Velrod found
// it set up, or with its own setup done and no rollback of its whole setup after. Workers added then join it on their own.
// Its other runs say nothing of it: turning public traffic off works on a cluster that's rolled back part way too.
func ClusterSetUp(id string) string {
	return `(` + ClusterConnected(id) + `
		OR EXISTS (SELECT 1 FROM setup_runs r WHERE r.cluster_id = ` + id + ` AND r.node_id IS NULL AND r.status = 'done' AND r.kind IN ('setup', 'upgrade')
			AND NOT EXISTS (SELECT 1 FROM rollbacks b WHERE b.cluster_id = ` + id + ` AND b.node_id IS NULL AND b.step = 'setup'
				AND b.created_at > r.created_at)))`
}

// Querier runs queries. A pool and a transaction both satisfy it, so nodes can be stored in the
// same transaction as their cluster.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Store keeps nodes in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// The nodes table joined with clusters (as c), for each node's cluster name, and with progressJoins, for its status
const nodeColumns = `n.id, n.cluster_id, c.name, n.role, n.name, n.address, n.ssh_port, n.ssh_user, n.internal_ip, n.created_at,
	EXISTS (SELECT 1 FROM rollbacks r WHERE r.node_id = n.id AND r.then_delete AND r.status IN ('queued', 'running')), n.connected, ` + progressColumns

func scanNode(row pgx.CollectableRow) (Node, error) {
	var n Node
	var p progress
	err := row.Scan(&n.ID, &n.ClusterID, &n.ClusterName, &n.Role, &n.Name, &n.Address, &n.SSHPort, &n.SSHUser, &n.InternalIP, &n.CreatedAt, &n.Removing,
		&p.connected, &p.rollback, &p.rollbackStep, &p.ownRollback, &p.rollbackAfterSetup, &p.rollbackAfterCheck,
		&p.setup, &p.stages, &p.stagesDone, &p.stagesFailed, &p.upgrade, &p.check, &p.results, &p.resultsFailed)
	n.Status, n.Connected = p.status(), p.connected
	return n, err
}

// AddWorker validates n and records it as a worker of the cluster it names. Invalid input returns a
// *validation.Error; a clash returns ErrNameTaken or ErrAddressTaken, and an unknown cluster
// ErrClusterNotFound. A worker added before setup is set up with the cluster, and one added once it's set up joins it
// on its own; a cluster in between returns ErrSetupUnfinished, one being upgraded scope.ErrUpgrading, and one being
// rolled back as a whole scope.ErrRollingBack.
// Joining a control plane needs a highly available cluster, which comes later.
func (s *Store) AddWorker(ctx context.Context, n New) (Node, error) {
	n.Role = RoleWorker
	n, err := n.Normalize()
	if err != nil {
		return Node{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()
	// Locks the cluster, as starting a setup does, so a worker isn't added as one starts
	if _, err := tx.Exec(ctx, `SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, n.ClusterID); err != nil {
		return Node{}, err
	}
	// In a statement of its own, which sees what committed while the lock waited
	var hasSetup, setUp, upgrading, rollingBack bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND node_id IS NULL), `+ClusterSetUp("c.id")+`,
			EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id AND kind = 'upgrade' AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND node_id IS NULL AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, n.ClusterID).Scan(&hasSetup, &setUp, &upgrading, &rollingBack)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Node{}, ErrClusterNotFound
	case err != nil:
		return Node{}, err
	case upgrading:
		// The upgrade covers the nodes it started with, so one added now would be left behind
		return Node{}, scope.ErrUpgrading
	case rollingBack:
		return Node{}, scope.ErrRollingBack
	case hasSetup && !setUp:
		return Node{}, ErrSetupUnfinished
	}
	node, err := Insert(ctx, tx, n)
	if err != nil {
		return Node{}, err
	}
	return node, tx.Commit(ctx)
}

// Insert stores n, which must be normalized, in the cluster it names. It returns the same errors
// as AddWorker for clashes and unknown clusters.
func Insert(ctx context.Context, q Querier, n New) (Node, error) {
	rows, _ := q.Query(ctx,
		`WITH n AS (
			INSERT INTO nodes (cluster_id, role, name, address, ssh_port, ssh_user, internal_ip, connected, ssh_host_key)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''))
			RETURNING *
		)
		SELECT `+nodeColumns+` FROM n JOIN clusters c ON c.id = n.cluster_id`+progressJoins,
		n.ClusterID, n.Role, n.Name, n.Address, n.SSHPort, n.SSHUser, n.internalIP(), n.Connected, hostKeyLine(n.HostKey))
	node, err := pgx.CollectExactlyOneRow(rows, scanNode)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.ConstraintName {
		case "nodes_cluster_id_name_key":
			return Node{}, ErrNameTaken
		case "nodes_address_ssh_port_key":
			return Node{}, ErrAddressTaken
		case "nodes_cluster_id_fkey":
			return Node{}, ErrClusterNotFound
		}
	}
	return node, err
}

// List returns every node, grouped by cluster (oldest cluster first), control planes before workers.
func (s *Store) List(ctx context.Context) ([]Node, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+nodeColumns+` FROM nodes n JOIN clusters c ON c.id = n.cluster_id`+progressJoins+`
		ORDER BY c.created_at, c.id, n.role = 'worker', n.created_at, n.id`)
	return pgx.CollectRows(rows, scanNode)
}

// Get returns the node with the ID, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Node, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+nodeColumns+` FROM nodes n JOIN clusters c ON c.id = n.cluster_id`+progressJoins+`
		WHERE n.id = $1`, id)
	n, err := pgx.CollectExactlyOneRow(rows, scanNode)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, ErrNotFound
	}
	return n, err
}

// InCluster returns the nodes of one cluster, control planes first, each role in the order added.
func (s *Store) InCluster(ctx context.Context, clusterID uuid.UUID) ([]Node, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+nodeColumns+` FROM nodes n JOIN clusters c ON c.id = n.cluster_id`+progressJoins+`
		WHERE n.cluster_id = $1 ORDER BY n.role = 'worker', n.created_at, n.id`, clusterID)
	return pgx.CollectRows(rows, scanNode)
}

// HostKeys returns the SSH host keys recorded for a cluster's nodes, by node ID. Nodes Velrod
// hasn't logged in to yet have none.
func HostKeys(ctx context.Context, q Querier, clusterID uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) {
	rows, _ := q.Query(ctx, `SELECT id, ssh_host_key FROM nodes WHERE cluster_id = $1 AND ssh_host_key IS NOT NULL`, clusterID)
	keys := map[uuid.UUID]ssh.PublicKey{}
	var id uuid.UUID
	var line string
	_, err := pgx.ForEachRow(rows, []any{&id, &line}, func() error {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return fmt.Errorf("node %s: parse its SSH host key: %w", id, err)
		}
		keys[id] = key
		return nil
	})
	return keys, err
}

// ReplaceHostKey records a node's new SSH host key, one Velrod made it with the person's permission and read back
// over a login it trusted.
func ReplaceHostKey(ctx context.Context, q Querier, nodeID uuid.UUID, key ssh.PublicKey) error {
	_, err := q.Exec(ctx, `UPDATE nodes SET ssh_host_key = $1 WHERE id = $2`, hostKeyLine(key), nodeID)
	return err
}

// RecordHostKey keeps the SSH host key a node presented at Velrod's first login. A key recorded
// earlier stays, since only a person can tell whether a changed key is expected.
func RecordHostKey(ctx context.Context, q Querier, nodeID uuid.UUID, key ssh.PublicKey) error {
	_, err := q.Exec(ctx, `UPDATE nodes SET ssh_host_key = $2 WHERE id = $1 AND ssh_host_key IS NULL`, nodeID, hostKeyLine(key))
	return err
}

// hostKeyLine is key as a line of authorized_keys, as nodes keep it, or empty without a key.
func hostKeyLine(key ssh.PublicKey) string {
	if key == nil {
		return ""
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}
