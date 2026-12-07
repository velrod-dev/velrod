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
)

var (
	// ErrNameTaken means another node in the same cluster already has the submitted name.
	ErrNameTaken = errors.New("a node with this name already exists in the cluster")
	// ErrAddressTaken means another node, in any cluster, already uses the submitted address and port.
	ErrAddressTaken = errors.New("a node at this address and SSH port already exists")
	// ErrClusterNotFound means the submitted cluster doesn't exist.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
	// ErrSetUp means the cluster has a setup, done, failed or under way, which a worker added now wouldn't be part of.
	ErrSetUp = errors.New("the cluster has a setup, which a worker added now wouldn't be part of")
	// ErrRollingBack means the cluster is being rolled back.
	ErrRollingBack = errors.New("the cluster is being rolled back")
)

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
const nodeColumns = "n.id, n.cluster_id, c.name, n.role, n.name, n.address, n.ssh_port, n.ssh_user, n.internal_ip, n.created_at, " + progressColumns

func scanNode(row pgx.CollectableRow) (Node, error) {
	var n Node
	var p progress
	err := row.Scan(&n.ID, &n.ClusterID, &n.ClusterName, &n.Role, &n.Name, &n.Address, &n.SSHPort, &n.SSHUser, &n.InternalIP, &n.CreatedAt,
		&p.rollback, &p.rollbackStep, &p.rollbackAfterSetup, &p.rollbackAfterCheck,
		&p.setup, &p.stages, &p.stagesDone, &p.stagesFailed, &p.check, &p.results, &p.resultsFailed)
	n.Status = p.status()
	return n, err
}

// AddWorker validates n and records it as a worker of the cluster it names. Invalid input returns a
// *validation.Error; a clash returns ErrNameTaken or ErrAddressTaken, and an unknown cluster
// ErrClusterNotFound. Workers join before setup, so a cluster with one returns ErrSetUp, and one being rolled back
// ErrRollingBack. Joining a control plane needs a highly available cluster, which comes later.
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
	var setUp, rollingBack bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = c.id),
			EXISTS (SELECT 1 FROM rollbacks WHERE cluster_id = c.id AND status IN ('queued', 'running'))
		FROM clusters c WHERE c.id = $1`, n.ClusterID).Scan(&setUp, &rollingBack)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Node{}, ErrClusterNotFound
	case err != nil:
		return Node{}, err
	case rollingBack:
		return Node{}, ErrRollingBack
	case setUp:
		return Node{}, ErrSetUp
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
			INSERT INTO nodes (cluster_id, role, name, address, ssh_port, ssh_user, internal_ip)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING *
		)
		SELECT `+nodeColumns+` FROM n JOIN clusters c ON c.id = n.cluster_id`+progressJoins,
		n.ClusterID, n.Role, n.Name, n.Address, n.SSHPort, n.SSHUser, n.internalIP())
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
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	_, err := q.Exec(ctx, `UPDATE nodes SET ssh_host_key = $1 WHERE id = $2`, line, nodeID)
	return err
}

// RecordHostKey keeps the SSH host key a node presented at Velrod's first login. A key recorded
// earlier stays, since only a person can tell whether a changed key is expected.
func RecordHostKey(ctx context.Context, q Querier, nodeID uuid.UUID, key ssh.PublicKey) error {
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	_, err := q.Exec(ctx, `UPDATE nodes SET ssh_host_key = $2 WHERE id = $1 AND ssh_host_key IS NULL`, nodeID, line)
	return err
}
