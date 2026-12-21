package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// CollectsCluster reports whether Velrod reads the cluster: it does while it's set up, until it's being deleted.
func CollectsCluster(c clusters.Cluster) bool {
	return c.SetUp && !c.Deleting
}

// Collects reports whether Velrod reads the node: it does while its cluster does, once the node is in it, until the
// node is being removed. A worker still joining has no Node to read.
func Collects(c clusters.Cluster, n nodes.Node) bool {
	return CollectsCluster(c) && n.Status.InCluster() && !n.Removing
}

// ClusterLister lists the clusters Velrod knows, with their nodes.
type ClusterLister interface {
	List(ctx context.Context) ([]clusters.Cluster, error)
}

// SignerSource gives Velrod's SSH key for logging in to nodes.
type SignerSource interface {
	Signer(ctx context.Context) (ssh.Signer, error)
}

const (
	// leaderLock is the Postgres advisory lock the worker reading nodes holds, so no two do: "velrod" in ASCII
	leaderLock int64 = 0x76656c726f64
	// leaderRetry is how often a worker that doesn't hold it tries for it again
	leaderRetry = 30 * time.Second
	// maxBackoff is the longest Velrod waits before logging in again to a node it couldn't log in to
	maxBackoff = 5 * time.Minute
	// writeTimeout bounds storing what a read found, which goes on past the read's own deadline, and as the worker stops
	writeTimeout = 10 * time.Second
)

// Collector reads every set-up cluster's nodes every Interval, and stores what it reads.
type Collector struct {
	pool     *pgxpool.Pool
	clusters ClusterLister
	keys     SignerSource
	store    *Store
	dial     dialFunc
	now      func() time.Time
	// hostKeys reads the host keys Velrod recorded for a cluster's nodes
	hostKeys func(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error)
	// clusters' state between reads, by cluster ID
	states map[uuid.UUID]*clusterState
}

// NewCollector returns a Collector that reads the clusters in pool and stores what it reads there.
func NewCollector(pool *pgxpool.Pool, clusters ClusterLister, keys SignerSource) *Collector {
	return &Collector{pool: pool, clusters: clusters, keys: keys, store: NewStore(pool), dial: dialSSH, now: time.Now,
		hostKeys: func(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) {
			return nodes.HostKeys(ctx, pool, clusterID)
		},
		states: map[uuid.UUID]*clusterState{}}
}

// Run reads nodes until ctx ends. Only one worker reads at a time: the one holding the leader lock, which the others
// wait for.
func (c *Collector) Run(ctx context.Context) {
	for {
		err := c.lead(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("stopped reading nodes' metrics", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(leaderRetry):
		}
	}
}

// lead reads nodes while this worker holds the leader lock, on a connection of its own, which keeps the lock until it
// closes. It returns at once when another worker holds it.
func (c *Collector) lead(ctx context.Context) error {
	pooled, err := c.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	defer conn.Close(context.Background())
	var held bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, leaderLock).Scan(&held); err != nil || !held {
		return err
	}
	slog.Info("reading nodes' metrics", "every", Interval)
	defer c.closeAll()

	for {
		// Reads start on the interval's marks, so every node's samples share times
		next := c.now().Truncate(Interval).Add(Interval)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Until(next)):
		}
		if err := conn.Ping(ctx); err != nil {
			return fmt.Errorf("lost the leader lock's connection: %w", err)
		}
		readCtx, cancel := context.WithTimeout(ctx, Interval-time.Second)
		c.read(readCtx, next)
		cancel()
	}
}

// read reads every set-up cluster's nodes at once, at mark.
func (c *Collector) read(ctx context.Context, mark time.Time) {
	list, err := c.clusters.List(ctx)
	if err != nil {
		slog.Warn("couldn't list the clusters to read", "err", err)
		return
	}
	var wg sync.WaitGroup
	reading := map[uuid.UUID]bool{}
	for _, cl := range list {
		if !CollectsCluster(cl) {
			continue
		}
		st := c.states[cl.ID]
		if st == nil {
			st = &clusterState{c: c, links: map[uuid.UUID]*nodeLink{}}
			c.states[cl.ID] = st
		}
		reading[cl.ID] = true
		wg.Go(func() {
			r := st.read(ctx, cl, mark)
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
			defer cancel()
			if err := c.store.write(writeCtx, r.samples, r.health); err != nil {
				slog.Warn("couldn't store what Velrod read of a cluster's nodes", "cluster", cl.Name, "err", err)
			}
			if r.state == nil {
				return
			}
			if err := c.store.writeState(writeCtx, *r.state); err != nil {
				slog.Warn("couldn't store what Velrod read of a cluster", "cluster", cl.Name, "err", err)
			}
		})
	}
	wg.Wait()
	for id, st := range c.states {
		if !reading[id] {
			st.close()
			delete(c.states, id)
		}
	}
}

func (c *Collector) closeAll() {
	for id, st := range c.states {
		st.close()
		delete(c.states, id)
	}
}

// clusterState is what Velrod keeps of a cluster between reads: its logins to the nodes, and its account's access.
type clusterState struct {
	c      *Collector
	links  map[uuid.UUID]*nodeLink
	access *kube.Access
	// nextState is when Velrod reads the cluster as a whole next: at once, then on each minute
	nextState time.Time
}

// clusterRead is what one read of a cluster found: each node's sample and health, and, once a minute, the cluster's
// state.
type clusterRead struct {
	samples []Sample
	health  []healthUpdate
	state   *stateUpdate
}

// nodeRead is what one read of a node found: the sample, nil when the kubelet didn't answer, what the node said of
// itself, nil when it didn't, what its Pods use, and why any of it failed.
type nodeRead struct {
	sample  *Sample
	host    *host
	pods    map[PodKey]podUsage
	problem string
}

// nodeLink is Velrod's login to a node, while it has one, and when it may try again after it couldn't log in.
type nodeLink struct {
	*link
	failures int
	retryAt  time.Time
	// lastErr is why Velrod couldn't log in last, which it says again until it tries again
	lastErr error
	// prev and prevHost are the node's running totals at the last read, from its kubelet and from the node itself,
	// which the next turns into rates
	prev     counters
	prevHost host
	// prevPods are its Pods' totals at the last read, for their rates
	prevPods map[PodKey]podCounters
}

// read reads the cluster's nodes, and returns their samples and what it found of each. Only it changes the cluster's
// state: the goroutine it starts for each node changes only that node's login.
func (st *clusterState) read(ctx context.Context, cl clusters.Cluster, mark time.Time) clusterRead {
	readState := !mark.Before(st.nextState)
	if readState {
		st.nextState = mark.Truncate(StateInterval).Add(StateInterval)
	}
	var read []nodes.Node
	var cp *nodes.Node
	links := map[uuid.UUID]*nodeLink{}
	for _, n := range cl.Nodes {
		if !Collects(cl, n) {
			continue
		}
		read = append(read, n)
		if cp == nil && n.Role == nodes.RoleControlPlane {
			cp = &n
		}
		links[n.ID] = st.links[n.ID]
		if links[n.ID] == nil {
			links[n.ID] = &nodeLink{}
		}
	}
	// Logins to nodes that left the cluster, or that Velrod no longer reads, end
	for id, nl := range st.links {
		if links[id] == nil && nl.link != nil {
			nl.close()
		}
	}
	st.links = links

	// Every node gets the same problem when Velrod can't reach the cluster at all
	failAll := func(problem string) clusterRead {
		r := clusterRead{health: make([]healthUpdate, len(read))}
		for i, n := range read {
			r.health[i] = healthUpdate{nodeID: n.ID, at: mark, problem: problem}
		}
		if readState {
			r.state = &stateUpdate{clusterID: cl.ID, at: mark, problem: problem}
		}
		return r
	}
	if cp == nil {
		return failAll("The cluster has no control plane in Velrod to read it through.")
	}
	hostKeys, err := st.c.hostKeys(ctx, cl.ID)
	if err != nil {
		slog.Warn("couldn't read the host keys of a cluster's nodes", "cluster", cl.Name, "err", err)
		return clusterRead{}
	}
	cpLink := st.links[cp.ID]
	if err := st.open(ctx, cpLink, *cp, hostKeys[cp.ID], mark); err != nil {
		return failAll(fmt.Sprintf("Velrod couldn't log in to the control plane, %s: %s", cp.Name, prose.EndSentence(err.Error())))
	}
	if !st.access.Fresh(mark) {
		if st.access, err = kube.ReadAccess(ctx, cpLink.login, kube.Observer); err != nil {
			st.drop(ctx, cpLink)
			return failAll(fmt.Sprintf("Velrod couldn't get a token for its account in the cluster on %s: %s", cp.Name, prose.EndSentence(err.Error())))
		}
	}
	api := cpLink.apiServer(st.access)
	kubeNodes, err := api.nodes(ctx)
	if err != nil {
		st.forget(err)
		st.drop(ctx, cpLink)
		return failAll(fmt.Sprintf("Velrod couldn't read the cluster's Nodes from its API server: %s", prose.EndSentence(err.Error())))
	}
	byName := make(map[string]kubeNode, len(kubeNodes))
	for _, kn := range kubeNodes {
		byName[kn.Metadata.Name] = kn
	}

	reads := make([]nodeRead, len(read))
	var wg sync.WaitGroup
	for i, n := range read {
		wg.Go(func() {
			if kn, ok := byName[n.Name]; ok {
				reads[i] = st.readNode(ctx, st.links[n.ID], n, hostKeys[n.ID], kn, mark)
			} else {
				reads[i].problem = fmt.Sprintf("The cluster has no Node named %s.", n.Name)
			}
		})
	}
	wg.Wait()
	r := clusterRead{health: make([]healthUpdate, len(read))}
	usage := map[PodKey]podUsage{}
	for i, n := range read {
		nr := reads[i]
		r.health[i] = healthUpdate{nodeID: n.ID, at: mark, read: nr.sample != nil, problem: nr.problem, host: nr.host}
		if kn, ok := byName[n.Name]; ok {
			r.health[i].kubernetes = kn.kubernetes()
		}
		if nr.sample != nil {
			r.samples = append(r.samples, *nr.sample)
		}
		maps.Copy(usage, nr.pods)
	}
	if readState {
		r.state = st.readState(ctx, api, cl, kubeNodes, usage, mark)
	}
	return r
}

// forget lets the account's token go when the API server refused it, as when it was revoked or the account deleted,
// so the next read gets another, giving the account its access again.
func (st *clusterState) forget(err error) {
	if unauthorized(err) {
		st.access = nil
	}
}

// readState reads the cluster as a whole, with what its Pods use from their kubelets.
func (st *clusterState) readState(ctx context.Context, api kubeAPI, cl clusters.Cluster, kubeNodes []kubeNode, usage map[PodKey]podUsage,
	mark time.Time) *stateUpdate {
	objects, err := api.readCluster(ctx, kubeNodes)
	if err != nil {
		st.forget(err)
		return &stateUpdate{clusterID: cl.ID, at: mark, problem: fmt.Sprintf("Velrod couldn't read the cluster's Pods and workloads from its API server: %s",
			prose.EndSentence(err.Error()))}
	}
	snap := objects.snapshot(usage, mark)
	nodeIDs := make(map[string]uuid.UUID, len(cl.Nodes))
	for _, n := range cl.Nodes {
		nodeIDs[n.Name] = n.ID
	}
	return &stateUpdate{clusterID: cl.ID, at: mark, snapshot: snap, pods: snap.podSamples(nodeIDs, mark)}
}

// readNode reads one node's kubelet, then the node itself.
func (st *clusterState) readNode(ctx context.Context, nl *nodeLink, n nodes.Node, hostKey ssh.PublicKey, kn kubeNode, mark time.Time) nodeRead {
	if err := st.open(ctx, nl, n, hostKey, mark); err != nil {
		return nodeRead{problem: fmt.Sprintf("Velrod couldn't log in to %s: %s", n.Name, prose.EndSentence(err.Error()))}
	}
	s, err := nl.summary(ctx, kn.kubeletAddress(), st.access)
	if err != nil {
		st.drop(ctx, nl)
		return nodeRead{problem: fmt.Sprintf("Velrod couldn't read the kubelet on %s at %s: %s", n.Name, kn.kubeletAddress(), prose.EndSentence(err.Error()))}
	}
	sample, cur := s.sample(n.ID, mark, nl.prev)
	nl.prev = cur
	pods, podTotals := s.pods(nl.prevPods)
	nl.prevPods = podTotals
	r := nodeRead{sample: &sample, pods: pods}
	h, err := nl.readHost(ctx)
	if err != nil {
		nl.prevHost = host{}
		st.drop(ctx, nl)
		r.problem = fmt.Sprintf("Velrod read the kubelet on %s, but not its load, disks and filesystems: %s", n.Name, prose.EndSentence(err.Error()))
		return r
	}
	h.addTo(&sample, nl.prevHost)
	nl.prevHost = h
	r.host = &h
	return r
}

// open logs in to the node unless Velrod has a login to it already, or couldn't log in lately and waits to try again,
// longer after each try that fails.
func (st *clusterState) open(ctx context.Context, nl *nodeLink, n nodes.Node, hostKey ssh.PublicKey, now time.Time) error {
	if nl.link != nil {
		return nil
	}
	if now.Before(nl.retryAt) {
		return nl.lastErr
	}
	l, err := st.login(ctx, remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}, hostKey)
	if err != nil {
		nl.failures++
		// The shift stops at 5, 8 minutes, past maxBackoff, so a long outage can't overflow it
		nl.retryAt, nl.lastErr = now.Add(min(Interval<<min(nl.failures-1, 5), maxBackoff)), err
		return err
	}
	nl.link, nl.failures, nl.retryAt, nl.lastErr = l, 0, time.Time{}, nil
	return nil
}

func (st *clusterState) login(ctx context.Context, t remote.Target, hostKey ssh.PublicKey) (*link, error) {
	if hostKey == nil {
		return nil, errors.New("Velrod has no host key recorded for it, so it can't be sure it's the right server")
	}
	signer, err := st.c.keys.Signer(ctx)
	if err != nil {
		return nil, err
	}
	l, err := openLink(ctx, st.c.dial, t, signer, hostKey)
	if err != nil {
		return nil, errors.New(precheck.LoginProblem(t, err))
	}
	return l, nil
}

// drop logs out of the node when a read through its login failed and the login no longer works, to log in again next time.
func (st *clusterState) drop(ctx context.Context, nl *nodeLink) {
	if nl.link == nil || nl.alive(ctx) {
		return
	}
	nl.close()
	nl.link = nil
}

func (st *clusterState) close() {
	for _, nl := range st.links {
		if nl.link != nil {
			nl.close()
		}
	}
}
