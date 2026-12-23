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
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// Stages of a run that brings public traffic in: the first on each node it comes in through, the rest, in order, on the
// control plane. One that takes it out again has the last alone, there too.
const (
	StagePorts          = "ports"
	StageGatewayAPI     = "gateway-api"
	StageCertManager    = "cert-manager"
	StageEnvoyGateway   = "envoy-gateway"
	StageGateway        = "gateway"
	StageGatewayRemoval = "gateway-removal"
)

var gatewayStages = []string{StageGatewayAPI, StageCertManager, StageEnvoyGateway, StageGateway}

// Gateways changes the nodes public traffic comes into clusters through. Each change is a setup run of its own kind,
// which brings the cluster to the nodes recorded: it puts there what public traffic needs, or with no nodes, takes it
// out.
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
	// Nodes are those it should come in through, in the cluster's order, none when it shouldn't
	Nodes []GatewayNode
	// Installed is whether what a run put there for it is, and Outdated whether that isn't what this Velrod would put
	Installed, Outdated bool
	// Run is the latest run that brought it in, changed its nodes or took it out, nil before the first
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
	// ErrNoGateway means public traffic never came into the cluster, so there's nothing to take out.
	ErrNoGateway = errors.New("the cluster takes no public traffic")
	// ErrOnlyWayIn means public traffic comes into the cluster through the node alone, which can't leave while it does.
	ErrOnlyWayIn = errors.New("public traffic comes into the cluster through the node alone")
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
	err := g.store.pool.QueryRow(ctx, `SELECT g.revision IS NOT NULL, coalesce(g.revision <> $2, false) FROM clusters c
		LEFT JOIN gateways g ON g.cluster_id = c.id WHERE c.id = $1`, clusterID, gateway.Revision).Scan(&out.Installed, &out.Outdated)
	if errors.Is(err, pgx.ErrNoRows) {
		return Gateway{}, ErrClusterNotFound
	}
	if err != nil {
		return Gateway{}, err
	}
	if out.Nodes, err = g.store.gatewayNodes(ctx, clusterID, picked); err != nil {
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

// Conditions on gateway_nodes: picked are those public traffic should come in through, and serving those it does. Kept are
// the serving ones whose addresses are KeepWorker's to keep: in a cluster that nothing is changing now, and that public
// traffic isn't part way turned off in.
const (
	picked  = "g.picked"
	serving = "g.serving"
	kept    = serving + ` AND EXISTS (SELECT 1 FROM gateway_nodes p WHERE p.cluster_id = g.cluster_id AND p.picked)
		AND NOT EXISTS (SELECT 1 FROM setup_runs r WHERE r.cluster_id = g.cluster_id AND r.node_id IS NULL AND r.status IN ('queued', 'running'))
		AND NOT EXISTS (SELECT 1 FROM rollbacks b WHERE b.cluster_id = g.cluster_id AND b.node_id IS NULL AND b.status IN ('queued', 'running'))`
)

// gatewayNodes are the cluster's nodes that which is true of, in the cluster's order.
func (s *Store) gatewayNodes(ctx context.Context, clusterID uuid.UUID, which string) ([]GatewayNode, error) {
	rows, _ := s.pool.Query(ctx, `SELECT g.node_id, g.addresses FROM gateway_nodes g JOIN nodes n ON n.id = g.node_id
		WHERE g.cluster_id = $1 AND `+which+` ORDER BY n.role = 'worker', n.created_at, n.id`, clusterID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[GatewayNode])
}

// recordServing records that a run let public traffic in through the nodes picked, and no others.
func (s *Store) recordServing(ctx context.Context, clusterID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `WITH left_out AS (DELETE FROM gateway_nodes WHERE cluster_id = $1 AND NOT picked)
		UPDATE gateway_nodes SET serving = true WHERE cluster_id = $1 AND picked`, clusterID)
	return err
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
	current, err := g.store.gatewayNodes(ctx, c.ID, picked)
	if err != nil {
		return GatewayPlan{}, err
	}
	signer, known, err := credentials(ctx, g.store.pool, g.keys, c.ID)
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
		p.Problems = []string{c.Nodes[0].Name + ": " + loginProblems[0]}
		return p, nil
	}
	r, err := conns[0].readGateway(ctx)
	if err != nil {
		p.Problems = []string{fmt.Sprintf("Velrod couldn't read the cluster from %s: %s", c.Nodes[0].Name, prose.Sentence(err))}
		return p, nil
	}
	p.Problems, p.Notes, p.Installs = r.Problems(), r.Uses(), r.Installs()

	var reads jobs.Group
	for i, n := range c.Nodes {
		switch {
		case n.Status != nodes.StatusSetUp && statusPhrases[n.Status] != "":
			p.Nodes[i].Problem = "It's " + statusPhrases[n.Status] + "."
		case conns[i] == nil:
			p.Nodes[i].Problem = loginProblems[i]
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

// Change queues a run that brings public traffic into the cluster through the nodes, or changes the nodes it comes in
// through, and updates what an older Velrod put there; with no nodes, it takes public traffic out, with what Velrod put
// there for it. Bringing it in reads the cluster's plan first, and returns a *GatewayBlockedError with its problems, or
// those of the nodes named. It returns ErrNodeNotFound for a node that isn't the cluster's; ErrNoGateway when there's
// nothing to take out; ErrClusterNotFound for an unknown cluster; and scope's busy errors while anything of the
// cluster's waits or runs.
func (g *Gateways) Change(ctx context.Context, clusterID uuid.UUID, nodeIDs []uuid.UUID) (Gateway, error) {
	if len(nodeIDs) > 0 {
		// Before the lock, which a plan's minute of reading would hold up every other start for
		if err := g.check(ctx, clusterID, nodeIDs); err != nil {
			return Gateway{}, err
		}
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
	if len(nodeIDs) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO gateways (cluster_id) VALUES ($1) ON CONFLICT DO NOTHING`, clusterID); err != nil {
			return Gateway{}, err
		}
	}
	var there bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateways WHERE cluster_id = $1)`, clusterID).Scan(&there); err != nil {
		return Gateway{}, err
	}
	if !there {
		return Gateway{}, ErrNoGateway
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_nodes SET picked = false WHERE cluster_id = $1`, clusterID); err != nil {
		return Gateway{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_nodes (cluster_id, node_id) SELECT DISTINCT $1::uuid, unnest($2::uuid[])
		ON CONFLICT (node_id) DO UPDATE SET picked = true, leaving = false`, clusterID, nodeIDs)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "gateway_nodes_node_id_fkey" {
		return Gateway{}, ErrNodeNotFound
	}
	if err != nil {
		return Gateway{}, err
	}
	// One that serves stays recorded until the run has let public traffic in elsewhere
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_nodes WHERE cluster_id = $1 AND NOT picked AND NOT serving`, clusterID); err != nil {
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

// check reads the cluster's plan, and returns what in it keeps public traffic from coming in through the nodes, as
// Change does.
func (g *Gateways) check(ctx context.Context, clusterID uuid.UUID, nodeIDs []uuid.UUID) error {
	plan, err := g.Plan(ctx, clusterID)
	if err != nil {
		return err
	}
	var problems []string
	for _, id := range nodeIDs {
		i := slices.IndexFunc(plan.Nodes, func(n GatewayPlanNode) bool { return n.ID == id })
		if i == -1 {
			return ErrNodeNotFound
		}
		if n := plan.Nodes[i]; n.Problem != "" {
			problems = append(problems, fmt.Sprintf("Public traffic can't come in through %s. %s", n.Name, n.Problem))
		}
	}
	if len(plan.Problems) > 0 {
		problems = plan.Problems
	}
	if len(problems) > 0 {
		return &GatewayBlockedError{Problems: problems}
	}
	return nil
}

// queueGateway queues a run, in tx, that brings the cluster to the nodes recorded for public traffic to come in through,
// for whoever ctx acts for.
func queueGateway(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], clusterID uuid.UUID) error {
	var on bool
	if err := tx.QueryRow(ctx, `UPDATE gateways SET there = true WHERE cluster_id = $1
		RETURNING EXISTS (SELECT 1 FROM gateway_nodes WHERE cluster_id = $1 AND picked)`, clusterID).Scan(&on); err != nil {
		return err
	}
	stages := gatewayStages
	if !on {
		stages = []string{StageGatewayRemoval}
	}
	by := actor.From(ctx)
	var runID uuid.UUID
	// An account removed by now records no ID, and keeps its name
	if err := tx.QueryRow(ctx, `INSERT INTO setup_runs (cluster_id, kind, requested_by, requested_by_name)
		VALUES ($1, 'gateway', (SELECT id FROM users WHERE id = $2), NULLIF($3, '')) RETURNING id`, clusterID, by.ID, by.Name).Scan(&runID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO setup_stages (run_id, node_id, stage, position)
			SELECT $1::uuid, node_id, $3::text, 0 FROM gateway_nodes WHERE cluster_id = $2 AND picked
		UNION ALL SELECT $1::uuid, n.id, s.stage, s.position FROM nodes n, unnest($4::text[]) WITH ORDINALITY AS s (stage, position)
			WHERE n.cluster_id = $2 AND n.role = 'control-plane'`, runID, clusterID, StagePorts, stages); err != nil {
		return err
	}
	_, err := client.InsertTx(ctx, tx, GatewayArgs{RunID: runID}, nil)
	return err
}

// putGatewayBack queues, in tx, a run that brings a cluster restored to how it was at since back to the nodes recorded,
// when a run changed how public traffic comes in after that.
func putGatewayBack(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], clusterID uuid.UUID, since time.Time) error {
	var changed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_runs WHERE cluster_id = $1 AND kind = 'gateway' AND created_at > $2)`,
		clusterID, since).Scan(&changed); err != nil || !changed {
		return err
	}
	return queueGateway(ctx, tx, client, clusterID)
}

// LeaveGateway records, in tx, that the node sc covers is leaving its cluster, so it's no way in to count on. Public
// traffic comes in through it until it has. It returns ErrOnlyWayIn when no other node is the way in that it is.
func LeaveGateway(ctx context.Context, tx pgx.Tx, sc scope.Scope) error {
	var alone bool
	err := tx.QueryRow(ctx, `UPDATE gateway_nodes g SET leaving = true WHERE node_id = $1
		RETURNING NOT EXISTS (SELECT 1 FROM gateway_nodes o WHERE o.cluster_id = g.cluster_id AND o.node_id <> g.node_id AND NOT o.leaving
			AND o.serving >= g.serving AND o.picked >= g.picked)`, sc.Node).Scan(&alone)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	case alone:
		return ErrOnlyWayIn
	}
	return nil
}

// gatewayOutdated is whether an older Velrod put there what public traffic comes into the cluster by.
func (s *Store) gatewayOutdated(ctx context.Context, clusterID uuid.UUID) (bool, error) {
	var outdated bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateways WHERE cluster_id = $1 AND revision <> $2)`, clusterID, gateway.Revision).Scan(&outdated)
	return outdated, err
}
