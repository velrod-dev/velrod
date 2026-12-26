package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// snapshot is what a rollback puts back on a node: its packages, holds, files, services, what runs, its kernel
// settings, images and iptables rules.
type snapshot struct {
	installed map[string]string
	held      []string
	files     map[string]string
	services  map[string]string
	running   []string
	sysctl    map[string]string
	images    []string
	rules     []string
	dirs      []string
	links     []string
	applied   string
	ipRules   map[string][]string
	mounts    []string
	observer  bool
}

func snap(m *fakeNode) snapshot {
	var running []string
	for name, active := range m.active {
		if active {
			running = append(running, name)
		}
	}
	slices.Sort(running)
	return snapshot{maps.Clone(m.installed), slices.Sorted(maps.Keys(m.held)), maps.Clone(m.files), maps.Clone(m.services), running,
		// Copied onto nil, so none is the same as an emptied list
		maps.Clone(m.sysctl), append([]string(nil), m.images...), append([]string(nil), m.rules...), slices.Sorted(maps.Keys(m.dirs)),
		append([]string(nil), m.links...), m.applied, maps.Clone(m.ipRules), append([]string(nil), m.mounts...), m.observer}
}

func setUpOn(t *testing.T, m *fakeNode, runtime clusters.Runtime, runID string) []Change {
	t.Helper()
	n := &node{s: m, sudo: true, log: func(runlog.Level, string) {}}
	changes, err := installPackages(t.Context(), n, clusters.Cluster{ContainerRuntime: runtime, KubernetesVersion: "1.37"}, uuid.MustParse(runID), "1.37")
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	return changes
}

// rollBackOn undoes the changes of each run given, oldest run first, as the worker does: newest first, in batches.
func rollBackOn(t *testing.T, m *fakeNode, runs ...[]Change) ([]string, error) {
	t.Helper()
	var log []string
	var undo []recorded
	for _, changes := range slices.Backward(runs) {
		for _, c := range slices.Backward(changes) {
			// Through JSON, as the record keeps it
			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var kept Change
			if err := json.Unmarshal(data, &kept); err != nil {
				t.Fatal(err)
			}
			undo = append(undo, recorded{change: kept})
		}
	}
	u := &undoer{node: &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}}
	coverPackages(undo)
	for len(undo) > 0 {
		batch := nextBatch(undo)
		if err := u.undo(t.Context(), batch); err != nil {
			return log, err
		}
		undo = undo[len(batch):]
	}
	return log, nil
}

func TestRollBackPutsTheNodeBack(t *testing.T) {
	for name, prepare := range map[string]func(m *fakeNode) clusters.Runtime{
		"containerd on a fresh node": func(*fakeNode) clusters.Runtime { return clusters.RuntimeContainerd },
		"CRI-O":                      func(*fakeNode) clusters.Runtime { return clusters.RuntimeCRIO },
		// Docker's containerd, which setup replaces, and the config its package left
		"containerd where Docker's was": func(m *fakeNode) clusters.Runtime {
			delete(m.installed, "runc")
			m.installed["containerd.io"] = "2.4.2-4~debian.13~trixie"
			m.files[containerdConfig] = `disabled_plugins = ["cri"]` + "\n"
			m.services["containerd"] = "enabled"
			m.start("containerd")
			return clusters.RuntimeContainerd
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newFakeNode()
			runtime := prepare(m)
			before := snap(m)
			changes := setUpOn(t, m, runtime, "01a24117-0000-7000-8000-000000000000")
			if reflect.DeepEqual(snap(m), before) {
				t.Fatal("setup changed nothing")
			}
			log, err := rollBackOn(t, m, changes)
			if err != nil {
				t.Fatalf("rollback: %v\n%s", err, strings.Join(log, "\n"))
			}
			if after := snap(m); !reflect.DeepEqual(after, before) {
				t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", after, before)
			}
		})
	}
}

func TestRollBackTwoSetups(t *testing.T) {
	// The second setup upgraded containerd, keeping the first one's binaries
	m := newFakeNode()
	before := snap(m)
	first := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	m.urls["https://github.com/containerd/containerd/releases/latest"] = "https://github.com/containerd/containerd/releases/tag/v2.4.4"
	second := setUpOn(t, m, clusters.RuntimeContainerd, "01a24200-0000-7000-8000-000000000000")
	if len(second) != 1 || second[0].Previous != "2.4.3" {
		t.Fatalf("second setup's changes = %+v", second)
	}
	// The second undone alone puts the first one's containerd back
	if _, err := rollBackOn(t, m, second); err != nil || m.files[containerdBin] != "containerd 2.4.3" || m.files[containerdBin+".velrod-01a24200"] != "" {
		t.Fatalf("err %v, containerd %q", err, m.files[containerdBin])
	}
	if _, err := rollBackOn(t, m, first); err != nil {
		t.Fatal(err)
	}
	if after := snap(m); !reflect.DeepEqual(after, before) {
		t.Errorf("after both:\n%+v\nwant:\n%+v", after, before)
	}
}

func TestRollBackStops(t *testing.T) {
	t.Run("before purging what setup didn't install", func(t *testing.T) {
		m := newFakeNode()
		changes := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		// Something installed since that needs the kubelet
		m.repo["kubelet-plugin"] = repoPackage{version: "1.0", deps: []string{"kubelet"}}
		m.installed["kubelet-plugin"] = "1.0"
		_, err := rollBackOn(t, m, changes)
		if err == nil || err.Error() != "purging kubernetes-cni, kubelet, kubectl, kubeadm and cri-tools would also remove kubelet-plugin, which setup didn't install; "+
			"remove what needs them first, or keep them" || m.installed["kubelet"] == "" {
			t.Errorf("err = %v, kubelet %q", err, m.installed["kubelet"])
		}
	})
	t.Run("before removing what someone else put in a directory setup made", func(t *testing.T) {
		m := newFakeNode()
		changes := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		m.files["/etc/containerd/conf.d/registries.toml"] = "# the server's own\n"
		_, err := rollBackOn(t, m, changes)
		if err == nil || err.Error() != "/etc/containerd isn't empty: setup made it, and /etc/containerd/conf.d has been put in it since; move that out, then roll back again" ||
			m.files["/etc/containerd/conf.d/registries.toml"] == "" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("before removing containerd's data while a container's filesystem is mounted in it", func(t *testing.T) {
		m := newFakeNode()
		changes := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		rootfs := "/run/containerd/io.containerd.runtime.v2.task/k8s.io/0a1b2c/rootfs"
		m.mounts = append(m.mounts, "512 22 0:61 / "+rootfs+" rw,relatime - overlay overlay rw")
		_, err := rollBackOn(t, m, changes)
		if err == nil || err.Error() != rootfs+" is still mounted, so containers still use containerd's data; stop them, then roll back again" ||
			!m.dirs["/var/lib/containerd"] {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("when a kept file is gone", func(t *testing.T) {
		m := newFakeNode()
		m.files[containerdConfig] = "# the server's own\n"
		changes := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		delete(m.files, containerdConfig+".velrod-01a24117")
		_, err := rollBackOn(t, m, changes)
		if err == nil || err.Error() != "the copy of /etc/containerd/config.toml setup kept, /etc/containerd/config.toml.velrod-01a24117, is gone, so it can't be put back" {
			t.Errorf("err = %v", err)
		}
	})
}

func TestUndone(t *testing.T) {
	for _, c := range []struct {
		change Change
		want   string
	}{
		{Change{Kind: ChangeFile, Path: containerdConfig, Backup: containerdConfig + ".velrod-1"}, "Put back the earlier /etc/containerd/config.toml, kept as /etc/containerd/config.toml.velrod-1."},
		{Change{Kind: ChangeFile, Path: containerdUnit}, "Removed " + containerdUnit + "."},
		{Change{Kind: ChangePackage, Name: "kubelet", Value: "1.37.3-1.1"}, "Purged kubelet 1.37.3-1.1."},
		{Change{Kind: ChangePackage, Name: "cri-o", Value: "1.37.0-1.1", Previous: "1.36.2-1.1"}, "Put cri-o back to 1.36.2-1.1."},
		{Change{Kind: ChangePackageRemoved, Name: "runc", Previous: "1.1.15"}, "Reinstalled runc 1.1.15."},
		{Change{Kind: ChangePackageHeld, Name: "kubelet"}, "Released the hold on kubelet."},
		{containerdRelease("2.4.3", ""), "Removed containerd 2.4.3: /usr/local/bin/containerd, containerd-shim-runc-v2, ctr and containerd-stress."},
		{containerdRelease("2.4.4", "2.4.3"), "Put containerd 2.4.3 back, in place of 2.4.4."},
		{Change{Kind: ChangeService, Name: "containerd"}, "Turned containerd off."},
		{Change{Kind: ChangeDirectory, Path: "/etc/containerd"}, "Removed the directory /etc/containerd."},
		{Change{Kind: ChangeRuntimeData, Name: "containerd", Files: []string{"/var/lib/containerd", "/run/containerd"}},
			"Removed containerd's data: /var/lib/containerd and /run/containerd."},
		{Change{Kind: ChangeControlPlane, Path: containerdSocket, Value: "v1.37.3"}, "Reset the control plane with kubeadm reset, then removed what that leaves: " +
			"iptables rules, images, network links and routing rules, CNI files, mounts and directories, and put back the kernel settings the cluster changed."},
		{Change{Kind: ChangePodNetwork, Name: "Flannel", Value: "0.28.11"}, "Deleted Flannel from the cluster; resetting the control plane removes what it left on the node."},
		{Change{Kind: ChangeJoin, Name: "10.0.0.1:6443", Value: "v1.37.3"}, "Reset the node with kubeadm reset, then removed what that leaves: iptables rules, " +
			"images, network links and routing rules, CNI files, mounts and directories, and put back the kernel settings the cluster changed."},
		{Change{Kind: ChangeKubeconfig, Name: "ops", Path: "/home/ops/.kube/config", Files: []string{"/home/ops/.kube"}},
			"Removed ops's copy of the cluster's admin kubeconfig, /home/ops/.kube/config."},
		{Change{Kind: ChangeKubeconfig, Name: "ops", Path: "/home/ops/.kube/config", Backup: "/home/ops/.kube/config.velrod-1"},
			"Put back the kubeconfig ops had at /home/ops/.kube/config."},
	} {
		if got := c.change.Undone(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.change, got, c.want)
		}
	}
}

// workBoth starts a River client running a setup worker and a rollback worker.
// startDeleting queues a rollback of the cluster's setup that deletes it once it's done, as deleting a cluster does.
func startDeleting(t *testing.T, pool *pgxpool.Pool, inserter *river.Client[pgx.Tx], clusterID uuid.UUID) rollback.Rollback {
	return startDeletingFor(t, t.Context(), pool, inserter, clusterID)
}

// startDeletingFor is startDeleting for whoever ctx acts for.
func startDeletingFor(t *testing.T, ctx context.Context, pool *pgxpool.Pool, inserter *river.Client[pgx.Tx], clusterID uuid.UUID) rollback.Rollback {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	r, err := rollback.Insert(ctx, tx, scope.Scope{Cluster: clusterID}, rollback.StepSetup, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inserter.InsertTx(t.Context(), tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRollbackThatDeletesTheCluster(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	cs := clusters.NewStore(pool)
	c := createCluster(t, pool, "doomed", 1)
	cp, w1 := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	checked(t, pool, c, "done", "passed", cp.ID, w1.ID)

	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	before := map[string]snapshot{cp.Address: snap(machines[cp.Address]), w1.Address: snap(machines[w1.Address])}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	// As velrod worker makes them, with no client of their own to queue jobs with
	w := NewWorker(NewStore(pool, nil), cs, keys)
	rw := NewRollbackWorker(NewStore(pool, nil), cs, keys)
	w.dial, rw.dial = dial, dial
	next := work(t, pool, func(workers *river.Workers) {
		river.AddWorker(workers, w)
		river.AddWorker(workers, rw)
		river.AddWorker(workers, precheck.NewRollbackWorker(precheck.NewStore(pool, nil), cs, keys))
	})
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("setup ended as %s", kind)
	}

	// The worker's packages can't be purged, so the rollback fails, and the cluster stays, no longer deleting
	worker := machines[w1.Address]
	purge := apt.Get + " purge kubernetes-cni kubelet kubectl kubeadm cri-tools"
	worker.fail[purge] = "E: Sub-process /usr/bin/dpkg returned an error code (1)\n"
	rollbacks := rollback.NewStore(pool)
	first := startDeleting(t, pool, inserter, c.ID)
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if latest, err := rollbacks.Latest(ctx, c.ID); err != nil || latest.ID != first.ID || latest.Status != rollback.Failed {
		t.Fatalf("LatestRollback = %+v, %v", latest, err)
	}
	if got, err := cs.Get(ctx, c.ID); err != nil || got.Deleting {
		t.Fatalf("after the failed rollback: %+v, %v", got, err)
	}
	lines, err := rollbacks.Logs(ctx, first.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	if last := lines[len(lines)-1]; last.Message != "The cluster stays. Deleting it again carries on from where this stopped." {
		t.Errorf("the log ends with %q", last.Message)
	}

	// Deleting it again undoes what's left of setup, then the checks roll back, which deletes the cluster
	delete(worker.fail, purge)
	startDeleting(t, pool, inserter, c.ID)
	for _, step := range []string{"setup", "checks"} {
		if kind := next(); kind != river.EventKindJobCompleted {
			t.Fatalf("the rollback of the %s ended as %s", step, kind)
		}
	}
	if _, err := cs.Get(ctx, c.ID); err != clusters.ErrNotFound {
		t.Errorf("the cluster is still there: %v", err)
	}
	for addr, m := range machines {
		if after := snap(m); !reflect.DeepEqual(after, before[addr]) {
			t.Errorf("%s after the rollback:\n%+v\nwant:\n%+v", addr, after, before[addr])
		}
	}
}

func workBoth(t *testing.T, w *Worker, rw *RollbackWorker) func() river.EventKind {
	t.Helper()
	return work(t, w.store.pool, func(workers *river.Workers) {
		river.AddWorker(workers, w)
		river.AddWorker(workers, rw)
	})
}

func TestRollbackWorker(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	cp, w1 := c.Nodes[0], c.Nodes[1]
	key := newSigner(t).PublicKey()
	for _, n := range c.Nodes {
		if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
			t.Fatal(err)
		}
	}
	checked(t, pool, c, "done", "passed", cp.ID, w1.ID)

	machines := map[string]*fakeNode{cp.Address: newFakeNode(), w1.Address: newFakeNode()}
	before := map[string]snapshot{cp.Address: snap(machines[cp.Address]), w1.Address: snap(machines[w1.Address])}
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	dial := func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		return machines[target.Address], nil
	}
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	w.dial, rw.dial = dial, dial
	next := workBoth(t, w, rw)

	if _, err := store.StartRollback(ctx, c.ID); err != ErrNoRun {
		t.Errorf("StartRollback before any setup: err = %v, want ErrNoRun", err)
	}
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("setup ended as %s", kind)
	}
	if latest, err := store.Latest(ctx, c.ID); err != nil || latest.Status != RunDone {
		t.Fatalf("setup = %+v, %v", latest, err)
	}
	// Upgraded twice since, to 1.39
	upgraded(t, pool, c.ID, "1.37.3", "1.38.2")
	upgraded(t, pool, c.ID, "1.38.2", "1.39.0")
	if _, err := pool.Exec(ctx, `UPDATE clusters SET kubernetes_version = '1.39' WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	// Its services kept data on the worker, which goes with the cluster, once its rollback gets that far
	if _, err := pool.Exec(ctx, `WITH p AS (INSERT INTO projects (name) VALUES ('Shop') RETURNING id),
			e AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT id, 'production', $1, 'shop-production' FROM p RETURNING id)
		INSERT INTO volumes (environment_id, name, claim, node_id, made_at, used) SELECT id, 'Files data', 'files-1', $2, now(), 4096 FROM e`, c.ID, w1.ID); err != nil {
		t.Fatal(err)
	}
	volume := func() (v volumes.Volume) {
		list, err := volumes.NewStore(pool, nil).List(ctx)
		if err != nil || len(list) != 1 {
			t.Fatalf("volumes %+v, %v", list, err)
		}
		return list[0]
	}
	version := func() string {
		got, err := clusters.NewStore(pool).Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.KubernetesVersion
	}

	// The worker's packages can't be purged the first time, so the rollback stops there
	worker := machines[w1.Address]
	purge := apt.Get + " purge kubernetes-cni kubelet kubectl kubeadm cri-tools"
	worker.fail[purge] = "E: Sub-process /usr/bin/dpkg returned an error code (1)\n"
	rollbacks := rollback.NewStore(pool)
	rb, err := store.StartRollback(ctx, c.ID)
	if err != nil || rb.Status != rollback.Queued || rb.Step != rollback.StepSetup {
		t.Fatalf("StartRollback = %+v, %v", rb, err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	latest, err := rollbacks.Latest(ctx, c.ID)
	if err != nil || latest.ID != rb.ID || latest.Status != rollback.Failed || latest.Error != "Rollback failed on worker-1." {
		t.Fatalf("LatestRollback = %+v, %v", latest, err)
	}
	if v := volume(); !v.Made || v.NodeID == nil {
		t.Errorf("after the failed rollback, its volume is %+v", v)
	}
	if v := version(); v != "1.39" {
		t.Errorf("after the failed rollback, the cluster is at %s", v)
	}
	// The control plane is back as it was, and the worker's holds are released; what's left is recorded for the next try
	if after := snap(machines[cp.Address]); !reflect.DeepEqual(after, before[cp.Address]) {
		t.Errorf("control plane after the rollback:\n%+v\nwant:\n%+v", after, before[cp.Address])
	}
	setup, err := store.Latest(ctx, c.ID)
	if err != nil {
		t.Fatalf("the setup went with a failed rollback: %v", err)
	}
	for _, n := range setup.Nodes {
		left := len(n.Stages[0].Changes)
		if n.NodeID == cp.ID && left != 0 || n.NodeID == w1.ID && left != 20-3 {
			t.Errorf("%s has %d changes left", n.NodeID, left)
		}
	}
	lines, err := rollbacks.Logs(ctx, rb.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	for _, l := range lines {
		log = append(log, string(l.Level)+" "+l.Message)
	}
	for _, line := range []string{"info Rolling setup back on cp-1 and worker-1.", "info Undoing 21 changes, newest first.", "info Released the hold on kubectl.",
		"success Rolled back: the node is as it was before setup.", "error Rollback failed on worker-1."} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}
	// Released once no other package manager holds dpkg's lock
	if !slices.ContainsFunc(log, func(l string) bool { return strings.HasPrefix(l, "info # "+apt.WaitForLock("apt-mark unhold ")) }) {
		t.Errorf("the hold wasn't released once dpkg's lock is free:\n%s", strings.Join(log, "\n"))
	}

	// The next try undoes what's left, then removes the setup
	delete(worker.fail, purge)
	_, err = store.StartRollback(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("rollback ended as %s", kind)
	}
	if latest, err := rollbacks.Latest(ctx, c.ID); err != nil || latest.Status != rollback.Done || latest.Error != "" {
		t.Errorf("LatestRollback = %+v, %v", latest, err)
	}
	for addr, m := range machines {
		if after := snap(m); !reflect.DeepEqual(after, before[addr]) {
			t.Errorf("%s after the rollback:\n%+v\nwant:\n%+v", addr, after, before[addr])
		}
	}
	// The next deploy makes it anew, wherever there's room then
	if v := volume(); v.Made || v.NodeID != nil || v.Used != nil {
		t.Errorf("after the rollback, its volume is %+v", v)
	}
	if !slices.ContainsFunc(worker.changed, func(ran string) bool {
		return strings.Contains(ran, "rm -rf --one-file-system /var/lib/velrod/volumes && rmdir --ignore-fail-on-non-empty /var/lib/velrod")
	}) {
		t.Error("the volumes' folders are left on the worker")
	}
	if _, err := store.Latest(ctx, c.ID); err != ErrNoRun {
		t.Errorf("the setup is left after the rollback: %v", err)
	}
	// The upgrades went with it, back to the release the cluster was set up at
	if _, err := (&Upgrades{access{store: store}}).Latest(ctx, c.ID); err != ErrNoRun {
		t.Errorf("an upgrade is left after the rollback: %v", err)
	}
	if v := version(); v != "1.37" {
		t.Errorf("after the rollback, the cluster is at %s, want 1.37", v)
	}
	// As if setup never ran: the clean check allows a setup again
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Errorf("Start after the rollback: %v", err)
	}
	if kind := next(); kind != river.EventKindJobCompleted {
		t.Fatalf("setup ended as %s", kind)
	}
}

func TestRollbackWaitsForTheRest(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 1)
	checked(t, pool, c, "done", "passed", c.Nodes[0].ID, c.Nodes[1].ID)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	exec(`INSERT INTO setup_runs (cluster_id, status) VALUES ($1, 'running')`, c.ID)
	if _, err := store.StartRollback(ctx, c.ID); err != scope.ErrSettingUp {
		t.Errorf("StartRollback during a setup: err = %v, want scope.ErrSettingUp", err)
	}
	exec(`UPDATE setup_runs SET status = 'done' WHERE cluster_id = $1`, c.ID)
	exec(`INSERT INTO precheck_runs (cluster_id, status) VALUES ($1, 'running')`, c.ID)
	if _, err := store.StartRollback(ctx, c.ID); err != scope.ErrChecking {
		t.Errorf("StartRollback during a check: err = %v, want scope.ErrChecking", err)
	}
	exec(`UPDATE precheck_runs SET status = 'failed' WHERE status = 'running'`)
	checked(t, pool, c, "done", "passed", c.Nodes[0].ID, c.Nodes[1].ID)

	// While a rollback runs, nothing else starts, another rollback included
	exec(`INSERT INTO rollbacks (cluster_id, step, status) VALUES ($1, 'setup', 'running')`, c.ID)
	if _, err := store.StartRollback(ctx, c.ID); err != scope.ErrRollingBack {
		t.Errorf("StartRollback during one: err = %v, want scope.ErrRollingBack", err)
	}
	if _, err := store.Start(ctx, c.ID); err != scope.ErrRollingBack {
		t.Errorf("Start during a rollback: err = %v, want scope.ErrRollingBack", err)
	}
	if _, err := precheck.NewStore(pool, inserter).Start(ctx, c.ID); err != scope.ErrRollingBack {
		t.Errorf("a check during a rollback: err = %v, want scope.ErrRollingBack", err)
	}
	if _, err := store.StartRollback(ctx, uuid.New()); err != ErrClusterNotFound {
		t.Errorf("StartRollback of an unknown cluster: err = %v", err)
	}
}

// stopAfter is a node whose job stops, as when the worker shuts down, just after it runs a command holding all of these;
// like an SSH login, it then runs nothing more.
type stopAfter struct {
	*fakeNode
	holding []string
	stop    func()
}

func (s stopAfter) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if err := ctx.Err(); err != nil {
		return remote.Output{}, err
	}
	out, err := s.fakeNode.Run(ctx, cmd, stdin)
	if !slices.ContainsFunc(s.holding, func(part string) bool { return !strings.Contains(cmd, part) }) {
		s.stop()
	}
	return out, err
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestRollbackRecordsWhatItUndidAsItStops(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	ctx := t.Context()
	inserter, err := jobs.NewClient(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool, inserter)
	c := createCluster(t, pool, "prod", 0)
	cp := c.Nodes[0]
	if err := nodes.RecordHostKey(ctx, pool, cp.ID, newSigner(t).PublicKey()); err != nil {
		t.Fatal(err)
	}
	checked(t, pool, c, "done", "passed", cp.ID)
	// An earlier install left another release's repository, which setup keeps a copy of as it replaces it
	m := newFakeNode()
	const earlier = "deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.gpg] https://pkgs.k8s.io/core:/stable:/v1.36/deb/ /\n"
	m.files[kubernetesSources] = earlier
	signer := newSigner(t)
	keys := signerFunc(func() (ssh.Signer, error) { return signer, nil })
	plain := func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (session, error) { return m, nil }
	// once works the job queued, then stops working
	once := func(worker river.Worker[Args], rollbacks river.Worker[RollbackArgs]) river.EventKind {
		t.Helper()
		workers := river.NewWorkers()
		river.AddWorker(workers, worker)
		river.AddWorker(workers, rollbacks)
		client, err := jobs.NewClient(pool, workers)
		if err != nil {
			t.Fatal(err)
		}
		events, cancel := client.Subscribe(river.EventKindJobCompleted, river.EventKindJobCancelled, river.EventKindJobFailed)
		defer cancel()
		if err := client.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := client.Stop(context.WithoutCancel(ctx)); err != nil {
				t.Errorf("stop worker: %v", err)
			}
		}()
		select {
		case e := <-events:
			return e.Kind
		case <-time.After(15 * time.Second):
			t.Fatal("the job didn't finish")
			return ""
		}
	}
	w := NewWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), keys)
	w.dial, rw.dial = plain, plain
	if _, err := store.Start(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if kind := once(w, rw); kind != river.EventKindJobCompleted {
		t.Fatalf("setup ended as %s", kind)
	}
	recorded := func() bool {
		t.Helper()
		run, err := store.Latest(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range run.Nodes[0].Stages {
			if slices.ContainsFunc(st.Changes, func(ch Change) bool { return ch.Kind == ChangeFile && ch.Path == kubernetesSources }) {
				return true
			}
		}
		return false
	}
	if !recorded() {
		t.Fatal("setup didn't record replacing the repository")
	}

	// The worker stops just as the rollback puts the copy back
	rb, err := store.StartRollback(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	rw.dial = func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (session, error) {
		return stopAfter{m, []string{"mv -f", kubernetesSources + ".velrod-"}, stop}, nil
	}
	job := &river.Job[RollbackArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 3}, Args: RollbackArgs{RollbackID: rb.ID}}
	if err := rw.Work(stopping, job); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: err = %v, want the cancellation, for River to put the job back", err)
	}
	// What it put back is no longer recorded
	if m.files[kubernetesSources] != earlier || recorded() {
		t.Errorf("the repository is %q, and still recorded: %v", m.files[kubernetesSources], recorded())
	}
	// So the next try carries on from there, rather than put it back again
	rw.dial = plain
	if kind := once(w, rw); kind != river.EventKindJobCompleted {
		t.Fatalf("next try ended as %s", kind)
	}
	if latest, err := rollback.NewStore(pool).Latest(ctx, c.ID); err != nil || latest.Status != rollback.Done {
		t.Errorf("rollback = %+v, %v", latest, err)
	}
}

func TestCoverPackages(t *testing.T) {
	// Newest first: an upgrade's kubelet and CRI-O, then setup's installs of them, and curl, which setup upgraded
	list := []recorded{
		{change: Change{Kind: ChangePackageHeld, Name: "kubelet"}},
		{change: Change{Kind: ChangePackage, Name: "kubelet", Value: "1.38.0-1.1", Previous: "1.37.4-1.1"}},
		{change: Change{Kind: ChangePackage, Name: "cri-o", Value: "1.38.1-1.1", Previous: "1.37.5-1.1"}},
		{change: Change{Kind: ChangeFile, Path: kubernetesSources, Backup: kubernetesSources + ".velrod-01a24117"}},
		{change: Change{Kind: ChangePackage, Name: "kubelet", Value: "1.37.4-1.1"}},
		{change: Change{Kind: ChangePackage, Name: "cri-o", Value: "1.37.5-1.1"}},
		{change: Change{Kind: ChangePackage, Name: "curl", Value: "8.14.1-2", Previous: "8.14.0-1"}},
	}
	coverPackages(list)
	var covered []int
	for i, r := range list {
		if r.covered {
			covered = append(covered, i)
		}
	}
	// The upgrade's package changes go with setup's installs; the rest are undone as ever
	if !slices.Equal(covered, []int{1, 2}) {
		t.Errorf("covered = %v", covered)
	}
	// A batch of reinstalls doesn't take in one that's covered
	batch := nextBatch([]recorded{{change: Change{Kind: ChangePackage, Name: "a", Previous: "1"}},
		{change: Change{Kind: ChangePackage, Name: "b", Previous: "1"}, covered: true}})
	if len(batch) != 1 {
		t.Errorf("batch = %+v", batch)
	}
}

// Deleting a cluster rolls its setup back, then its checks: the worker queues the second, for whoever asked for the first.
// An account removed while the first runs leaves its name on the second, which is queued as soon as the first is done.
// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestTheNextRollbackIsForTheSameRequester(t *testing.T) {
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprintf("removed while it runs %v", removed), func(t *testing.T) {
			pool := databasetest.NewMigrated(t)
			ctx := t.Context()
			inserter, err := jobs.NewClient(pool, nil)
			if err != nil {
				t.Fatal(err)
			}
			c := createCluster(t, pool, "doomed", 1)
			checked(t, pool, c, "done", "passed", c.Nodes[0].ID, c.Nodes[1].ID)
			key := newSigner(t).PublicKey()
			for _, n := range c.Nodes {
				if err := nodes.RecordHostKey(ctx, pool, n.ID, key); err != nil {
					t.Fatal(err)
				}
			}
			ada := databasetest.Requester(t, pool, "Ada Lovelace")
			signer := newSigner(t)
			// The worker has read the rollback, Ada's ID with it, by the time it reads its key
			rw := NewRollbackWorker(NewStore(pool, nil), clusters.NewStore(pool), signerFunc(func() (ssh.Signer, error) {
				if removed {
					if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, ada.ID); err != nil {
						return nil, err
					}
				}
				return signer, nil
			}))
			rw.dial = func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (session, error) {
				return newFakeNode(), nil
			}
			next := work(t, pool, func(workers *river.Workers) {
				river.AddWorker(workers, rw)
				river.AddWorker(workers, leaveChecksRollback{})
			})

			first := startDeletingFor(t, actor.With(ctx, ada), pool, inserter, c.ID)
			if first.RequestedBy != ada {
				t.Fatalf("the setup's rollback recorded %+v, want Ada", first.RequestedBy)
			}
			if kind := next(); kind != river.EventKindJobCompleted {
				t.Fatalf("the setup's rollback ended as %s, want it completed at once", kind)
			}
			then, err := rollback.NewStore(pool).Latest(ctx, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := ada
			if removed {
				want = actor.Actor{Name: ada.Name}
			}
			if then.ID == first.ID || then.Step != rollback.StepChecks || then.Status != rollback.Queued || then.RequestedBy != want {
				t.Fatalf("the next rollback = %+v, want the checks', queued, for %+v", then, want)
			}
		})
	}
}

// leaveChecksRollback takes the job of a rollback of the checks and does nothing, so that rollback stays queued to be read.
type leaveChecksRollback struct {
	river.WorkerDefaults[precheck.RollbackArgs]
}

func (leaveChecksRollback) Work(context.Context, *river.Job[precheck.RollbackArgs]) error { return nil }
