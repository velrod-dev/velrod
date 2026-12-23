package setup

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// Stages of a run that brings public traffic in: the first on each node it comes in through, the rest, in order, on the
// control plane.
const (
	StagePorts        = "ports"
	StageGatewayAPI   = "gateway-api"
	StageCertManager  = "cert-manager"
	StageEnvoyGateway = "envoy-gateway"
	StageGateway      = "gateway"
)

var gatewayStages = []string{StageGatewayAPI, StageCertManager, StageEnvoyGateway, StageGateway}

// Gateways brings public traffic into clusters, changes the nodes it comes in through, and takes it out again. Each
// change is a setup run of its own kind.
type Gateways struct {
	store    *Store
	clusters ClusterGetter
	keys     SignerSource
	dial     dialFunc
}

// NewGateways returns Gateways that record runs in store and log in to nodes with the key keys gives.
func NewGateways(store *Store, clusters ClusterGetter, keys SignerSource) *Gateways {
	return &Gateways{store: store, clusters: clusters, keys: keys, dial: dialSSH}
}

// Gateway is how public traffic reaches a cluster.
type Gateway struct {
	// On is whether someone asked for it, and not since for it to go, whether or not a run has got there
	On bool
	// Installed is whether a run got through since, and Outdated whether what it put there isn't what this Velrod would
	Installed, Outdated bool
	// Nodes are those it comes in through, in the cluster's order
	Nodes []GatewayNode
	// Run is the latest run that brought it in, or changed it, nil before the first and once it's gone
	Run *Run
}

// GatewayNode is a node public traffic comes in through, at its own addresses, none until a run has read them.
type GatewayNode struct {
	ID        uuid.UUID
	Addresses []netip.Addr
}

// GatewayPlan is what bringing public traffic into a cluster would do, and what stands in its way.
type GatewayPlan struct {
	Nodes []GatewayPlanNode
	// Installs are what Velrod would put there, without what someone else has already
	Installs []gateway.Release
	// Problems say what keeps Velrod from it, and Notes what of someone else's it would use, each a sentence or two
	Problems, Notes []string
}

// GatewayPlanNode is a node public traffic could come in through.
type GatewayPlanNode struct {
	ID        uuid.UUID
	Name      string
	Role      nodes.Role
	Addresses []netip.Addr
	// Problem says why it can't, empty when it can
	Problem string
	// Suggested is whether Velrod would pick it: the nodes there are now, or else those that take workloads
	Suggested bool
}

var (
	// ErrNoGateway means public traffic doesn't come into the cluster, so there's nothing to turn off.
	ErrNoGateway = errors.New("the cluster takes no public traffic")
	// ErrNoGatewayNodes means a start named no node.
	ErrNoGatewayNodes = errors.New("public traffic needs a node to come in through")
)

// GatewayBlockedError says what keeps public traffic from coming in, as its plan does.
type GatewayBlockedError struct {
	Problems []string
}

func (e *GatewayBlockedError) Error() string { return strings.Join(e.Problems, " ") }

// GatewayArgs is the job that works one run of the gateway's.
type GatewayArgs struct {
	RunID uuid.UUID `json:"runId"`
}

func (GatewayArgs) Kind() string { return "gateway" }

// InsertOpts gives a run two more tries after a database error, from where the last left off, as a setup's does.
func (GatewayArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// Get returns how public traffic reaches the cluster.
func (g *Gateways) Get(ctx context.Context, clusterID uuid.UUID) (Gateway, error) {
	var out Gateway
	var revision *string
	err := g.store.pool.QueryRow(ctx, `SELECT coalesce(g.wanted, false), g.revision FROM clusters c LEFT JOIN gateways g ON g.cluster_id = c.id
		WHERE c.id = $1`, clusterID).Scan(&out.On, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return Gateway{}, ErrClusterNotFound
	}
	if err != nil {
		return Gateway{}, err
	}
	out.Installed = out.On && revision != nil
	out.Outdated = out.Installed && *revision != gateway.Revision
	if out.Nodes, err = g.store.gatewayNodes(ctx, clusterID); err != nil {
		return Gateway{}, err
	}
	rows, _ := g.store.pool.Query(ctx, `SELECT `+runColumns+` FROM setup_runs WHERE cluster_id = $1 AND kind = 'gateway'
		ORDER BY created_at DESC, id DESC LIMIT 1`, clusterID)
	run, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return Gateway{}, err
	}
	if run, err = g.store.withStages(ctx, run); err != nil {
		return Gateway{}, err
	}
	out.Run = &run
	return out, nil
}

// gatewayNodes are the nodes public traffic comes into the cluster through, in the cluster's order.
func (s *Store) gatewayNodes(ctx context.Context, clusterID uuid.UUID) ([]GatewayNode, error) {
	rows, _ := s.pool.Query(ctx, `SELECT g.node_id, g.addresses FROM gateway_nodes g JOIN nodes n ON n.id = g.node_id
		WHERE g.cluster_id = $1 ORDER BY n.role = 'worker', n.created_at, n.id`, clusterID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[GatewayNode])
}

// Plan reads the cluster from its nodes, changing nothing, and says what bringing public traffic in would do, or keeps it
// from. It returns ErrClusterNotFound for an unknown cluster, and an error when Velrod's own SSH key or records can't be
// read.
func (g *Gateways) Plan(ctx context.Context, clusterID uuid.UUID) (GatewayPlan, error) {
	c, err := g.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return GatewayPlan{}, ErrClusterNotFound
	}
	if err != nil {
		return GatewayPlan{}, err
	}
	p := GatewayPlan{Nodes: make([]GatewayPlanNode, len(c.Nodes))}
	for i, n := range c.Nodes {
		p.Nodes[i] = GatewayPlanNode{ID: n.ID, Name: n.Name, Role: n.Role}
	}
	if !c.SetUp {
		p.Problems = []string{"The cluster isn't set up yet, so there's nothing for public traffic to reach."}
		return p, nil
	}
	current, err := g.store.gatewayNodes(ctx, c.ID)
	if err != nil {
		return GatewayPlan{}, err
	}
	signer, err := g.keys.Signer(ctx)
	if err != nil {
		return GatewayPlan{}, fmt.Errorf("read Velrod's SSH key: %w", err)
	}
	known, err := nodes.HostKeys(ctx, g.store.pool, c.ID)
	if err != nil {
		return GatewayPlan{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, planTimeout)
	defer cancel()
	conns, loginProblems, bug := connectAll(ctx, g.dial, c, signer, known)
	defer closeAll(conns)
	if bug != nil {
		return GatewayPlan{}, bug
	}
	// The cluster has one control plane, listed first, which it's read through
	if conns[0] == nil {
		p.Problems = []string{loginProblems[0]}
		return p, nil
	}
	r, err := conns[0].readGateway(ctx)
	if err != nil {
		p.Problems = []string{fmt.Sprintf("Velrod couldn't read the cluster from %s: %s", c.Nodes[0].Name, prose.Sentence(err))}
		return p, nil
	}
	p.Problems, p.Notes = r.Problems(), r.Uses()
	for _, part := range []struct {
		release gateway.Release
		there   gateway.Part
	}{{gateway.GatewayAPI, r.GatewayAPI}, {gateway.CertManager, r.CertManager}, {gateway.EnvoyGateway, r.EnvoyGateway}} {
		if !part.there.Theirs() {
			p.Installs = append(p.Installs, part.release)
		}
	}

	var reads jobs.Group
	for i, n := range c.Nodes {
		switch {
		case n.Status != nodes.StatusSetUp && statusPhrases[n.Status] != "":
			p.Nodes[i].Problem = "It's " + statusPhrases[n.Status] + "."
		case conns[i] == nil:
			_, why, _ := strings.Cut(loginProblems[i], ": ")
			p.Nodes[i].Problem = why
		default:
			reads.Go(func() {
				have, err := conns[i].readGatewayNode(ctx, c)
				if err != nil {
					p.Nodes[i].Problem = prose.Sentence(err)
					return
				}
				p.Nodes[i].Addresses, p.Nodes[i].Problem = have.Addresses, r.NodeProblem(n.Name, have)
			})
		}
	}
	if bug := reads.Wait(); bug != nil {
		return GatewayPlan{}, bug
	}
	suggest(p.Nodes, current, r)
	if len(p.Problems) == 0 && !slices.ContainsFunc(p.Nodes, func(n GatewayPlanNode) bool { return n.Problem == "" }) {
		p.Problems = []string{"None of the cluster's nodes can take public traffic now."}
	}
	return p, nil
}

// suggest marks the nodes Velrod would pick: those public traffic comes in through now, or else the workers that take
// workloads, or with none, whichever nodes can.
func suggest(list []GatewayPlanNode, current []GatewayNode, r gateway.Reading) {
	for _, pick := range []func(n GatewayPlanNode) bool{
		func(n GatewayPlanNode) bool {
			return slices.ContainsFunc(current, func(c GatewayNode) bool { return c.ID == n.ID })
		},
		func(n GatewayPlanNode) bool { return n.Role == nodes.RoleWorker && r.Nodes[n.Name].TakesWorkloads },
		func(GatewayPlanNode) bool { return true },
	} {
		picked := false
		for i, n := range list {
			if n.Problem == "" && pick(n) {
				list[i].Suggested, picked = true, true
			}
		}
		if picked {
			return
		}
	}
}

// readGateway reads, on the control plane, what the cluster has that bears on public traffic.
func (n *node) readGateway(ctx context.Context) (gateway.Reading, error) {
	out, ok, err := n.read(ctx, kube.Prelude+gateway.ReadScript)
	if err != nil {
		return gateway.Reading{}, err
	}
	if !ok {
		return gateway.Reading{}, errors.New("the API server didn't answer")
	}
	return gateway.Parse(out)
}

// readGatewayNode reads what the node has that bears on public traffic coming in through it.
func (n *node) readGatewayNode(ctx context.Context, c clusters.Cluster) (gateway.NodeReading, error) {
	out, ok, err := n.read(ctx, gateway.NodeScript)
	if err != nil {
		return gateway.NodeReading{}, err
	}
	if !ok {
		return gateway.NodeReading{}, errors.New("couldn't read what listens on the node, and its addresses")
	}
	return gateway.ParseNode(out, c.PodNetworkCIDR, c.ServiceCIDR)
}

// Start queues a run that brings public traffic into the cluster through the nodes, or changes the nodes it comes in
// through, and updates what an older Velrod put there. It reads the cluster's plan first, and returns a
// *GatewayBlockedError with its problems, or those of the nodes named; ErrNoGatewayNodes with none; ErrNodeNotFound for
// one that isn't the cluster's; ErrClusterNotFound for an unknown cluster; and scope's busy errors while anything of the
// cluster's waits or runs.
func (g *Gateways) Start(ctx context.Context, clusterID uuid.UUID, nodeIDs []uuid.UUID) (Gateway, error) {
	if len(nodeIDs) == 0 {
		return Gateway{}, ErrNoGatewayNodes
	}
	// Read before the lock, which a plan's minute of reading would hold up every other start for
	plan, err := g.Plan(ctx, clusterID)
	if err != nil {
		return Gateway{}, err
	}
	problems := plan.Problems
	for _, id := range nodeIDs {
		i := slices.IndexFunc(plan.Nodes, func(n GatewayPlanNode) bool { return n.ID == id })
		if i == -1 {
			return Gateway{}, ErrNodeNotFound
		}
		if n := plan.Nodes[i]; n.Problem != "" && len(plan.Problems) == 0 {
			problems = append(problems, fmt.Sprintf("Public traffic can't come in through %s. %s", n.Name, n.Problem))
		}
	}
	if len(problems) > 0 {
		return Gateway{}, &GatewayBlockedError{Problems: problems}
	}

	tx, err := g.store.pool.Begin(ctx)
	if err != nil {
		return Gateway{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, busy, err := scope.LockCluster(ctx, tx, clusterID)
	if err != nil {
		return Gateway{}, err
	}
	if err := busy.Err(); err != nil {
		return Gateway{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateways (cluster_id, wanted) VALUES ($1, true)
		ON CONFLICT (cluster_id) DO UPDATE SET wanted = true, changed_at = now(), removed = '[]', lost = false, revision = CASE WHEN gateways.wanted THEN gateways.revision END`, clusterID); err != nil {
		return Gateway{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_nodes WHERE cluster_id = $1 AND node_id <> ALL($2)`, clusterID, nodeIDs); err != nil {
		return Gateway{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_nodes (cluster_id, node_id) SELECT $1, unnest($2::uuid[]) ON CONFLICT (node_id) DO NOTHING`, clusterID, nodeIDs)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "gateway_nodes_node_id_fkey" {
		return Gateway{}, ErrNodeNotFound
	}
	if err != nil {
		return Gateway{}, err
	}
	if err := queueGateway(ctx, tx, g.store.jobs, clusterID); err != nil {
		return Gateway{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Gateway{}, err
	}
	return g.Get(ctx, clusterID)
}

// queueGateway queues a run, in tx, that brings the cluster to how its gateway's records say public traffic comes in,
// for whoever ctx acts for.
func queueGateway(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], clusterID uuid.UUID) error {
	by := actor.From(ctx)
	var runID uuid.UUID
	// An account removed by now records no ID, and keeps its name
	if err := tx.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, kind, requested_by, requested_by_name)
		VALUES ($1, 'gateway', (SELECT id FROM users WHERE id = $2), NULLIF($3, '')) RETURNING id`, clusterID, by.ID, by.Name).Scan(&runID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO setup_stages (run_id, node_id, stage, position)
			SELECT $1::uuid, node_id, $3::text, 0 FROM gateway_nodes WHERE cluster_id = $2
		UNION ALL SELECT $1::uuid, n.id, s.stage, s.position FROM nodes n, unnest($4::text[]) WITH ORDINALITY AS s (stage, position)
			WHERE n.cluster_id = $2 AND n.role = 'control-plane'`, runID, clusterID, StagePorts, gatewayStages); err != nil {
		return err
	}
	_, err := client.InsertTx(ctx, tx, GatewayArgs{RunID: runID}, nil)
	return err
}

// StartRollback queues taking public traffic out of the cluster again: what Velrod put there for it is deleted, and what
// someone else did stays. It returns ErrNoGateway when it doesn't come in, ErrClusterNotFound for an unknown cluster, and
// scope's busy errors while anything of the cluster's waits or runs.
func (g *Gateways) StartRollback(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	tx, err := g.store.pool.Begin(ctx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, busy, err := scope.LockCluster(ctx, tx, clusterID)
	if err != nil {
		return rollback.Rollback{}, err
	}
	if err := busy.Err(); err != nil {
		return rollback.Rollback{}, err
	}
	var on bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateways WHERE cluster_id = $1 AND wanted)`, clusterID).Scan(&on); err != nil {
		return rollback.Rollback{}, err
	}
	if !on {
		return rollback.Rollback{}, ErrNoGateway
	}
	r, err := queueGatewayRollback(ctx, tx, g.store.jobs, clusterID)
	if err != nil {
		return rollback.Rollback{}, err
	}
	return r, tx.Commit(ctx)
}

func queueGatewayRollback(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], clusterID uuid.UUID) (rollback.Rollback, error) {
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: clusterID}, rollback.StepGateway, false, false)
	if err != nil {
		return rollback.Rollback{}, err
	}
	_, err = client.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil)
	return r, err
}

// loseGateway records, in tx, that the cluster was restored to how it was at since, when that was before how public
// traffic comes in last changed.
func loseGateway(ctx context.Context, tx pgx.Tx, clusterID uuid.UUID, since time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE gateways SET lost = true WHERE cluster_id = $1 AND changed_at > $2`, clusterID, since)
	return err
}

// putGatewayBack queues, in tx, what brings a cluster whose gateway was lost back to how its records say public traffic
// comes in: a run, or once it was turned off, a rollback.
func putGatewayBack(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], clusterID uuid.UUID) error {
	var wanted bool
	err := tx.QueryRow(ctx, `UPDATE gateways SET lost = false WHERE cluster_id = $1 AND lost RETURNING wanted`, clusterID).Scan(&wanted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	case wanted:
		return queueGateway(ctx, tx, client, clusterID)
	}
	_, err = queueGatewayRollback(ctx, tx, client, clusterID)
	return err
}
