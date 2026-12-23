package clusters

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

var (
	// ErrNameTaken means another cluster already has the submitted name.
	ErrNameTaken = errors.New("a cluster with this name already exists")
	// ErrNotFound means no cluster has the ID.
	ErrNotFound = errors.New("the cluster doesn't exist")
)

// NodeError says which submitted node clashed with an existing one. Err is nodes.ErrAddressTaken.
type NodeError struct {
	Index int
	Err   error
}

func (e *NodeError) Error() string { return fmt.Sprintf("nodes[%d]: %v", e.Index, e.Err) }
func (e *NodeError) Unwrap() error { return e.Err }

// Store keeps clusters, with their nodes, in Postgres.
type Store struct {
	pool  *pgxpool.Pool
	nodes *nodes.Store
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, nodes: nodes.NewStore(pool)}
}

// latestRun is the newest of the cluster's runs, its own or one of its nodes', of any kind, as an Activity in JSON, or
// NULL before the first
const latestRun = `(SELECT jsonb_build_object('kind', kind, 'status', status, 'nodeId', node_id, 'step', step,
		'thenDelete', then_delete, 'checksFailed', checks_failed, 'fromRelease', from_release, 'toRelease', to_release,
		'createdAt', created_at, 'finishedAt', finished_at)
	FROM (SELECT 'checks' AS kind, status, node_id, NULL AS step, false AS then_delete,
			status = 'done' AND EXISTS (SELECT 1 FROM precheck_results r WHERE r.run_id = precheck_runs.id AND r.status = 'failed') AS checks_failed,
			NULL AS from_release, NULL AS to_release, created_at, finished_at FROM precheck_runs WHERE cluster_id = clusters.id
		-- With no node for public traffic to come in through, the last run that changed that turned it off
		UNION ALL SELECT CASE WHEN kind = 'gateway' AND NOT EXISTS (SELECT 1 FROM gateway_nodes g WHERE g.cluster_id = clusters.id AND g.picked)
				THEN 'gateway-off' ELSE kind END,
			status, node_id, NULL, false, false, from_release, to_release, created_at, finished_at
			FROM setup_runs WHERE cluster_id = clusters.id
		UNION ALL SELECT 'rollback', status, node_id, step, then_delete, false, NULL, NULL, created_at, finished_at
			FROM rollbacks WHERE cluster_id = clusters.id) runs
	ORDER BY created_at DESC LIMIT 1)`

var clusterColumns = `id, name, kubernetes_version, container_runtime, cni, pod_network_cidr, service_cidr,
	dns_domain, coalesce(control_plane_endpoint, ''), schedule_on_control_plane, kubectl_for_ssh_user, created_at,
	EXISTS (SELECT 1 FROM rollbacks r WHERE r.cluster_id = clusters.id AND r.node_id IS NULL AND r.then_delete AND r.status IN ('queued', 'running')), ` +
	nodes.ClusterSetUp("clusters.id") + `, ` + nodes.ClusterConnected("clusters.id") + `, ` + latestRun

func scanCluster(row pgx.CollectableRow) (Cluster, error) {
	var c Cluster
	err := row.Scan(&c.ID, &c.Name, &c.KubernetesVersion, &c.ContainerRuntime, &c.CNI, &c.PodNetworkCIDR,
		&c.ServiceCIDR, &c.DNSDomain, &c.ControlPlaneEndpoint, &c.ScheduleOnControlPlane, &c.KubectlForSSHUser, &c.CreatedAt, &c.Deleting, &c.SetUp,
		&c.Connected, &c.Activity)
	return c, err
}

// Create validates n and stores the cluster with all its nodes, or nothing. Invalid input returns a
// *validation.Error; a clash returns ErrNameTaken, or a *NodeError naming the node whose address
// and SSH port another cluster's node already uses.
func (s *Store) Create(ctx context.Context, n New) (Cluster, error) {
	v, err := n.normalize()
	if err != nil {
		return Cluster{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Cluster{}, err
	}
	// A no-op once committed
	defer func() { _ = tx.Rollback(ctx) }()

	var id uuid.UUID
	err = tx.QueryRow(ctx,
		`INSERT INTO clusters (name, kubernetes_version, container_runtime, cni, pod_network_cidr, service_cidr,
			dns_domain, control_plane_endpoint, schedule_on_control_plane, kubectl_for_ssh_user)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), $9, $10)
		 RETURNING id`,
		v.Name, v.KubernetesVersion, v.ContainerRuntime, v.CNI, v.podNetwork, v.services,
		v.DNSDomain, v.ControlPlaneEndpoint, v.ScheduleOnControlPlane, v.KubectlForSSHUser).Scan(&id)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "clusters_name_key" {
		return Cluster{}, ErrNameTaken
	}
	if err != nil {
		return Cluster{}, err
	}

	created := make([]nodes.Node, len(v.Nodes))
	for i, node := range v.Nodes {
		node.ClusterID = id
		created[i], err = nodes.Insert(ctx, tx, node)
		if errors.Is(err, nodes.ErrAddressTaken) {
			return Cluster{}, &NodeError{Index: i, Err: err}
		}
		if err != nil {
			return Cluster{}, err
		}
	}
	// Read once its nodes are in, which say whether it's connected, and so set up
	rows, _ := tx.Query(ctx, `SELECT `+clusterColumns+` FROM clusters WHERE id = $1`, id)
	c, err := pgx.CollectExactlyOneRow(rows, scanCluster)
	if err != nil {
		return Cluster{}, err
	}
	// Control planes come first, as everywhere else clusters are listed
	c.Nodes = created
	sortNodes(c.Nodes)

	// The database checks at commit that the cluster has a control plane
	if err := tx.Commit(ctx); err != nil {
		return Cluster{}, err
	}
	return c, nil
}

// List returns every cluster with its nodes, oldest first.
func (s *Store) List(ctx context.Context) ([]Cluster, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+clusterColumns+` FROM clusters ORDER BY created_at, id`)
	list, err := pgx.CollectRows(rows, scanCluster)
	if err != nil {
		return nil, err
	}
	all, err := s.nodes.List(ctx)
	if err != nil {
		return nil, err
	}

	byCluster := make(map[uuid.UUID][]nodes.Node, len(list))
	for _, n := range all {
		byCluster[n.ClusterID] = append(byCluster[n.ClusterID], n)
	}
	for i := range list {
		list[i].Nodes = byCluster[list[i].ID]
	}
	return list, nil
}

// Get returns the cluster with its nodes, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Cluster, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+clusterColumns+` FROM clusters WHERE id = $1`, id)
	c, err := pgx.CollectExactlyOneRow(rows, scanCluster)
	if errors.Is(err, pgx.ErrNoRows) {
		return Cluster{}, ErrNotFound
	}
	if err != nil {
		return Cluster{}, err
	}
	c.Nodes, err = s.nodes.InCluster(ctx, id)
	return c, err
}

func sortNodes(list []nodes.Node) {
	controlPlanesFirst := func(n nodes.Node) int {
		if n.Role == nodes.RoleControlPlane {
			return 0
		}
		return 1
	}
	// Stable, so nodes of the same role keep the order they were added in
	slices.SortStableFunc(list, func(a, b nodes.Node) int { return controlPlanesFirst(a) - controlPlanesFirst(b) })
}
