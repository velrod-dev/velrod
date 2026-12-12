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
	"github.com/jackc/pgx/v5"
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

// joinedLab is someone else's cluster, which Velrod connected, with cp-1 and worker-1, and w2, which Velrod joined to it.
type joinedLab struct {
	pool                          *pgxpool.Pool
	inserter                      *river.Client[pgx.Tx]
	c                             clusters.Cluster
	cpMachine, worker1, w2Machine *fakeNode
	mu                            *sync.Mutex
	ran                           *[]string
	// next waits for the next job to end
	next func() river.EventKind
}

func newJoinedLab(t *testing.T) *joinedLab {
	t.Helper()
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
	mu.Lock()
	ran = nil
	mu.Unlock()
	return &joinedLab{pool, inserter, c, cpMachine, worker1, w2Machine, &mu, &ran, next}
}

// deleteRollingBack queues the rollback of the cluster's setup that deleting it with rollBack does, and waits for it.
func (l *joinedLab) deleteRollingBack(t *testing.T) river.EventKind {
	t.Helper()
	ctx := t.Context()
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: l.c.ID}, rollback.StepSetup, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.inserter.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return l.next()
}

// at is where in what ran a command on machine first did, or -1.
func (l *joinedLab) at(machine, command string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.IndexFunc(*l.ran, func(cmd string) bool { return strings.HasPrefix(cmd, machine+": ") && strings.Contains(cmd, command) })
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDeletingAConnectedClusterRemovesOnlyTheWorkersVelrodSetUp(t *testing.T) {
	quickNetwork(t, time.Minute)
	l := newJoinedLab(t)

	// Deleting it rolls back the whole cluster's setup, then its checks, the last of which deletes it, as deletion queues them
	if kind := l.deleteRollingBack(t); kind != river.EventKindJobCompleted {
		t.Fatalf("setup rollback ended as %s", kind)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("checks rollback ended as %s", kind)
	}
	if _, err := clusters.NewStore(l.pool).Get(t.Context(), l.c.ID); !errors.Is(err, clusters.ErrNotFound) {
		t.Errorf("the cluster is still in Velrod: %v", err)
	}

	// The cluster stays up: w2 leaves it as kubeadm removes a node, and the nodes it came with stay as they were
	drained, reset, deleted := l.at("cp-1", " drain "), l.at("w2", "kubeadm reset --force"), l.at("cp-1", " delete node ")
	if drained == -1 || reset == -1 || deleted == -1 || drained > reset || reset > deleted {
		t.Errorf("drain at %d, reset at %d, delete at %d; want them in that order:\n%s", drained, reset, deleted, strings.Join(*l.ran, "\n"))
	}
	if l.w2Machine.installed["kubelet"] != "" || l.at("cp-1", "kubeadm reset") != -1 || l.cpMachine.installed["kubelet"] == "" {
		t.Errorf("kubelet %q on w2; the control plane reset: %v, its kubelet %q", l.w2Machine.installed["kubelet"], l.at("cp-1", "kubeadm reset") != -1,
			l.cpMachine.installed["kubelet"])
	}
	if names := l.cpMachine.nodeNames(); !slices.Equal(names, []string{"cp-1", "worker-1"}) {
		t.Errorf("the cluster's Nodes = %q, want the two it came with", names)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDeletingAnUpgradedConnectedClusterLeavesTheNodesItCameWith(t *testing.T) {
	quickNetwork(t, time.Minute)
	l := newJoinedLab(t)
	// Upgraded since, which gave every node stages, and left a backup on the control plane
	up := upgraded(t, l.pool, l.c.ID, "1.37.3", "1.37.4")
	backup := backupsDir + "/" + up.String()[:8]
	if _, err := l.pool.Exec(t.Context(), `UPDATE setup_stages SET changes = jsonb_build_array(jsonb_build_object('kind', 'backup', 'path', $3::text))
		WHERE run_id = $1 AND node_id = $2 AND stage = 'backup'`, up, l.c.Nodes[0].ID, backup); err != nil {
		t.Fatal(err)
	}

	if kind := l.deleteRollingBack(t); kind != river.EventKindJobCompleted {
		t.Fatalf("setup rollback ended as %s", kind)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("checks rollback ended as %s", kind)
	}
	// w2 leaves; the nodes the cluster came with stay in it, as they were, but for the upgrade's backup
	var drained []string
	for _, cmd := range *l.ran {
		if _, args, ok := strings.Cut(cmd, " drain "); ok {
			drained = append(drained, strings.Fields(strings.NewReplacer("'", " ", `\`, " ").Replace(args))[0])
		}
	}
	if !slices.Equal(drained, []string{"w2"}) || l.at("cp-1", "kubeadm reset") != -1 {
		t.Errorf("drained %q; the control plane reset: %v", drained, l.at("cp-1", "kubeadm reset") != -1)
	}
	if l.at("w2", "kubeadm reset --force") == -1 || l.at("cp-1", "rm -rf ") == -1 || l.at("cp-1", backup) == -1 {
		t.Errorf("w2 left: %v; the backup went: %v\n%s", l.at("w2", "kubeadm reset --force") != -1, l.at("cp-1", backup) != -1,
			strings.Join(*l.ran, "\n"))
	}
	if names := l.cpMachine.nodeNames(); !slices.Equal(names, []string{"cp-1", "worker-1"}) {
		t.Errorf("the cluster's Nodes = %q, want the two it came with", names)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestDeletingAConnectedClusterAgainFinishesRemovingItsWorkers(t *testing.T) {
	quickNetwork(t, time.Minute)
	l := newJoinedLab(t)

	// The first try undoes everything setup changed on w2, then can't delete its Node
	deleteNode := kubectl + " delete node 'w2' --ignore-not-found"
	l.cpMachine.fail[deleteNode] = "error: the server is currently unable to handle the request\n"
	if kind := l.deleteRollingBack(t); kind != river.EventKindJobCompleted {
		t.Fatalf("the first setup rollback ended as %s", kind)
	}
	var status string
	if err := l.pool.QueryRow(t.Context(), `SELECT status FROM rollbacks WHERE cluster_id = $1 ORDER BY created_at DESC LIMIT 1`, l.c.ID).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("the first rollback is %q, %v; want it failed", status, err)
	}
	if l.w2Machine.installed["kubelet"] != "" || l.cpMachine.k8sNodes["w2"] == nil {
		t.Fatalf("after the first try: kubelet %q on w2, its Node %v; want setup undone and the Node left", l.w2Machine.installed["kubelet"], l.cpMachine.k8sNodes["w2"] != nil)
	}

	// Deleting it again picks up there, though w2 has no changes left to undo
	delete(l.cpMachine.fail, deleteNode)
	if kind := l.deleteRollingBack(t); kind != river.EventKindJobCompleted {
		t.Fatalf("the second setup rollback ended as %s", kind)
	}
	if kind := l.next(); kind != river.EventKindJobCompleted {
		t.Fatalf("checks rollback ended as %s", kind)
	}
	if names := l.cpMachine.nodeNames(); !slices.Equal(names, []string{"cp-1", "worker-1"}) {
		t.Errorf("the cluster's Nodes = %q, want w2's gone", names)
	}
	if _, err := clusters.NewStore(l.pool).Get(t.Context(), l.c.ID); !errors.Is(err, clusters.ErrNotFound) {
		t.Errorf("the cluster is still in Velrod: %v", err)
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRemovingAWorkerAConnectedClusterCameWith(t *testing.T) {
	quickNetwork(t, time.Minute)
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := createCluster(t, pool, "prod", 1)
	connected(t, pool, c)
	cp, w1 := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, id := range []uuid.UUID{cp.ID, w1.ID} {
		if err := nodes.RecordHostKey(ctx, pool, id, key); err != nil {
			t.Fatal(err)
		}
	}
	// Someone else's control plane, and a worker they joined to it, with an app's image and a rule of their own
	cpMachine, w1Machine := newFakeNode(), newFakeNode()
	withControlPlane(t, cpMachine)
	for _, pkg := range []string{"kubelet", "kubeadm", "kubectl", "kubernetes-cni"} {
		w1Machine.installed[pkg] = w1Machine.repo[pkg].version
	}
	w1Machine.files[kubeletConf] = "kubeadm"
	// On a runtime socket of their own, which kubeadm keeps for the node
	w1Machine.files["/var/lib/kubelet/instance-config.yaml"] = "containerRuntimeEndpoint: \"unix:///run/theirs/containerd.sock\"\n"
	w1Machine.active["kubelet"], w1Machine.active["kubepods.slice"] = true, true
	w1Machine.images = append(w1Machine.images, "sha256:proxy", "sha256:pause", "sha256:their-app")
	w1Machine.rules = append(w1Machine.rules, ":KUBE-SERVICES - [0:0]", "-A INPUT -p tcp --dport 22 -j ACCEPT")
	cpMachine.k8sNodes = map[string]*fakeNode{"cp-1": cpMachine, "worker-1": w1Machine}
	var mu sync.Mutex
	var ran []string
	machines := map[string]session{cp.Address: recording{cpMachine, "cp-1", &mu, &ran}, w1.Address: recording{w1Machine, "worker-1", &mu, &ran}}
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		if m, ok := machines[target.Address]; ok {
			return m, nil
		}
		return nil, errors.New("no such node")
	}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	rw.dial = dial
	next := work(t, pool, func(workers *river.Workers) { river.AddWorker(workers, rw) })

	// Removing it rolls back its setup, as deletion queues it, which deletes it as it finishes
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: c.ID, Node: &w1.ID}, rollback.StepSetup, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inserter.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("the removal ended as %s", kind)
	}
	if _, err := nodes.NewStore(pool).Get(ctx, w1.ID); !errors.Is(err, nodes.ErrNotFound) {
		t.Errorf("worker-1 is still in Velrod: %v", err)
	}

	// It leaves as kubeadm removes a node: drained, reset, its Node deleted
	at := func(machine, command string) int {
		return slices.IndexFunc(ran, func(cmd string) bool { return strings.HasPrefix(cmd, machine+": ") && strings.Contains(cmd, command) })
	}
	drained, reset, deleted := at("cp-1", " drain "), at("worker-1", "kubeadm reset --force"), at("cp-1", " delete node ")
	if drained == -1 || reset == -1 || deleted == -1 || drained > reset || reset > deleted {
		t.Errorf("drain at %d, reset at %d, delete at %d; want them in that order:\n%s", drained, reset, deleted, strings.Join(ran, "\n"))
	} else if !strings.Contains(ran[reset], "unix:///run/theirs/containerd.sock") {
		t.Errorf("reset on another runtime socket than its kubelet's: %s", ran[reset])
	}
	if names := cpMachine.nodeNames(); !slices.Equal(names, []string{"cp-1"}) {
		t.Errorf("the cluster's Nodes = %q, want only its control plane", names)
	}
	if w1Machine.active["kubelet"] || w1Machine.active["kubepods.slice"] || slices.ContainsFunc(w1Machine.rules, func(r string) bool { return strings.Contains(r, "KUBE-") }) {
		t.Errorf("worker-1 still runs as a node: kubelet %v, Pods' slices %v, rules %q", w1Machine.active["kubelet"], w1Machine.active["kubepods.slice"], w1Machine.rules)
	}
	// What it came with stays: its packages, its images and the rules that aren't the cluster's
	if w1Machine.installed["kubelet"] == "" || !slices.Contains(w1Machine.images, "sha256:their-app") || !slices.Contains(w1Machine.images, "sha256:pause") ||
		!slices.Contains(w1Machine.rules, "-A INPUT -p tcp --dport 22 -j ACCEPT") || at("worker-1", "apt-get") != -1 {
		t.Errorf("worker-1 lost what it came with: kubelet %q, images %q, rules %q:\n%s", w1Machine.installed["kubelet"], w1Machine.images, w1Machine.rules, strings.Join(ran, "\n"))
	}
	if at("cp-1", "kubeadm reset") != -1 {
		t.Error("the control plane was reset")
	}
}
