package nodes

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNameTaken means another node in the same cluster already has the submitted name.
	ErrNameTaken = errors.New("a node with this name already exists in the cluster")
	// ErrAddressTaken means another node, in any cluster, already uses the submitted address and port.
	ErrAddressTaken = errors.New("a node at this address and SSH port already exists")
	// ErrClusterNotFound means the submitted cluster doesn't exist.
	ErrClusterNotFound = errors.New("the cluster doesn't exist")
)

// Querier runs queries. A pool and a transaction both satisfy it, so nodes can be stored in the
// same transaction as their cluster.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Store keeps nodes in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// The nodes table joined with clusters (as c), for each node's cluster name
const nodeColumns = "n.id, n.cluster_id, c.name, n.role, n.name, n.address, n.ssh_port, n.ssh_user, n.internal_ip, n.created_at"

func scanNode(row pgx.CollectableRow) (Node, error) {
	var n Node
	err := row.Scan(&n.ID, &n.ClusterID, &n.ClusterName, &n.Role, &n.Name, &n.Address, &n.SSHPort, &n.SSHUser, &n.InternalIP, &n.CreatedAt)
	return n, err
}

// AddWorker validates n and records it as a worker of the cluster it names. Invalid input returns a
// *validation.Error; a clash returns ErrNameTaken or ErrAddressTaken, and an unknown cluster
// ErrClusterNotFound. Joining a control plane needs a highly available cluster, which comes later.
func (s *Store) AddWorker(ctx context.Context, n New) (Node, error) {
	n.Role = RoleWorker
	n, err := n.Normalize()
	if err != nil {
		return Node{}, err
	}
	return Insert(ctx, s.pool, n)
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
		SELECT `+nodeColumns+` FROM n JOIN clusters c ON c.id = n.cluster_id`,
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
	rows, _ := s.pool.Query(ctx, `SELECT `+nodeColumns+` FROM nodes n JOIN clusters c ON c.id = n.cluster_id
		ORDER BY c.created_at, c.id, n.role = 'worker', n.created_at, n.id`)
	return pgx.CollectRows(rows, scanNode)
}
