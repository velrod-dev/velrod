package setup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// connected marks every node the cluster has now as found set up, as connecting the cluster does.
func connected(t *testing.T, pool *pgxpool.Pool, c clusters.Cluster) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE nodes SET connected = true WHERE cluster_id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestConnectedClusterSetsUpOnlyTheWorkersAddedToIt(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	connected(t, pool, c)

	// Even with every node checked, setting up what someone else set up would reset its control plane
	checked(t, pool, c, "done", "passed", c.Nodes[0].ID, c.Nodes[1].ID)
	if _, err := store.Start(ctx, c.ID); !errors.Is(err, scope.ErrConnected) {
		t.Errorf("the whole cluster: err = %v, want scope.ErrConnected", err)
	}
	for _, n := range c.Nodes {
		nodeChecked(t, pool, c, n.ID, "done", "passed")
		if _, err := store.StartNode(ctx, n.ID); !errors.Is(err, scope.ErrConnected) {
			t.Errorf("%s, which it came with: err = %v, want scope.ErrConnected", n.Name, err)
		}
	}
	w2 := joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, w2.ID, "done", "passed")
	if run, err := store.StartNode(ctx, w2.ID); err != nil || run.NodeID == nil || *run.NodeID != w2.ID {
		t.Errorf("a worker added to it: StartNode = %+v, %v; want a run of w2", run, err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDeletingAConnectedClusterRemovesOnlyTheWorkersVelrodSetUp(t *testing.T) {
	quickNetwork(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	connected(t, pool, c)
	cp, w2 := c.Nodes[0], joiningNode(t, pool, c, "w2")
	nodeChecked(t, pool, c, w2.ID, "done", "passed")
	key := newSigner(t).PublicKey()
	for _, id := range []uuid.UUID{cp.ID, c.Nodes[1].ID, w2.ID} {
		if err := nodes.RecordHostKey(ctx, pool, id, key); err != nil {
			t.Fatal(err)
		}
	}
	// Someone else's control plane, which worker-1 already joined
	cpMachine, w2Machine := newFakeNode(), newFakeNode()
	withControlPlane(t, cpMachine)
	cpMachine.applied, cpMachine.clusterNodes = "the Pod network", 3
	var mu sync.Mutex
	var ran []string
	machines := map[string]session{cp.Address: recording{cpMachine, "cp-1", &mu, &ran}, w2.Address: recording{w2Machine, "w2", &mu, &ran}}
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		if m, ok := machines[target.Address]; ok {
			return m, nil
		}
		t.Errorf("logged in to %s, which someone else set up", target.Address)
		return nil, errors.New("no such node")
	}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	w.dial, rw.dial = dial, dial
	next := work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, w)
		river.AddWorker(workers, rw)
		river.AddWorker(workers, precheck.NewRollbackWorker(precheck.NewStore(pool, nil), clusters.NewStore(pool), keys))
	})
	if _, err := store.StartNode(ctx, w2.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("w2's setup ended as %s", kind)
	}
	worker1 := newFakeNode()
	cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "worker-1": worker1, "w2": w2Machine}
	ran = nil

	// Deleting it rolls back the whole cluster's setup, then its checks, the last of which deletes it, as deletion queues them
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: c.ID}, rollback.StepSetup, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inserter.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"setup rollback", "checks rollback"} {
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("%s ended as %s", job, kind)
		}
	}
	if _, err := clusters.NewStore(pool).Get(ctx, c.ID); !errors.Is(err, clusters.ErrNotFound) {
		t.Errorf("the cluster is still in Velrod: %v", err)
	}

	// The cluster stays up: w2 leaves it as kubeadm removes a node, and the nodes it came with stay as they were
	at := func(machine, command string) int {
		return slices.IndexFunc(ran, func(cmd string) bool { return strings.HasPrefix(cmd, machine+": ") && strings.Contains(cmd, command) })
	}
	drained, reset, deleted := at("cp-1", " drain "), at("w2", "kubeadm reset --force"), at("cp-1", " delete node ")
	if drained == -1 || reset == -1 || deleted == -1 || drained > reset || reset > deleted {
		t.Errorf("drain at %d, reset at %d, delete at %d; want them in that order:\n%s", drained, reset, deleted, strings.Join(ran, "\n"))
	}
	if w2Machine.installed["kubelet"] != "" || at("cp-1", "kubeadm reset") != -1 || cpMachine.installed["kubelet"] == "" {
		t.Errorf("kubelet %q on w2; the control plane reset: %v, its kubelet %q", w2Machine.installed["kubelet"], at("cp-1", "kubeadm reset") != -1,
			cpMachine.installed["kubelet"])
	}
	if names := cpMachine.nodeNames(); !slices.Equal(names, []string{"cp-1", "worker-1"}) {
		t.Errorf("the cluster's Nodes = %q, want the two it came with", names)
	}
}
