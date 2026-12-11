package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// ErrBackupGone means the cluster's latest upgrade can't be rolled back: a later one, rolled back since, replaced its
// backup with its own.
var ErrBackupGone = errors.New("a later upgrade replaced the upgrade's backup")

// JoinedSinceError names the nodes that joined the cluster after its latest upgrade, which the upgrade's backup doesn't
// know, so rolling it back would leave them newer than the API server.
type JoinedSinceError struct {
	Nodes []string
}

func (e *JoinedSinceError) Error() string {
	return fmt.Sprintf("%s joined the cluster after the upgrade", prose.JoinAnd(e.Nodes))
}

// StartRollback queues a rollback of the cluster's latest upgrade, which restores every node from the backup taken
// right before it: the cluster loses whatever changed in it since. It returns ErrNoRun when the cluster has no upgrade,
// ErrBackupGone when a later one replaced its backup, a *JoinedSinceError for nodes the backup doesn't know, and
// scope's busy errors while anything of the cluster's waits or runs.
func (u *Upgrades) StartRollback(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error) {
	tx, err := u.store.pool.Begin(ctx)
	if err != nil {
		return rollback.Rollback{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sc, busy, err := scope.LockCluster(ctx, tx, clusterID)
	if err != nil {
		return rollback.Rollback{}, err
	}
	if err := busy.Err(); err != nil {
		return rollback.Rollback{}, err
	}
	var runID uuid.UUID
	var gone bool
	err = tx.QueryRow(ctx, `SELECT r.id, EXISTS (SELECT 1 FROM rollbacks b WHERE b.cluster_id = r.cluster_id AND b.step = 'upgrade'
			AND b.status = 'done' AND b.created_at > r.created_at)
		FROM setup_runs r WHERE r.cluster_id = $1 AND r.kind = 'upgrade' ORDER BY r.created_at DESC, r.id DESC LIMIT 1`, clusterID).Scan(&runID, &gone)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return rollback.Rollback{}, ErrNoRun
	case err != nil:
		return rollback.Rollback{}, err
	case gone:
		return rollback.Rollback{}, ErrBackupGone
	}
	rows, _ := tx.Query(ctx, `SELECT name FROM nodes n WHERE cluster_id = $1
		AND NOT EXISTS (SELECT 1 FROM setup_stages st WHERE st.run_id = $2 AND st.node_id = n.id) ORDER BY created_at, id`, clusterID, runID)
	joined, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return rollback.Rollback{}, err
	}
	if len(joined) > 0 {
		return rollback.Rollback{}, &JoinedSinceError{Nodes: joined}
	}
	r, err := rollback.Insert(ctx, tx, sc, rollback.StepUpgrade, false, false)
	if err != nil {
		return rollback.Rollback{}, err
	}
	if _, err := u.store.jobs.InsertTx(ctx, tx, RollbackArgs{RollbackID: r.ID}, nil); err != nil {
		return rollback.Rollback{}, err
	}
	return r, tx.Commit(ctx)
}

// restore rolls the cluster's latest upgrade back from its backup, as the etcd docs restore a cluster: with every API
// server stopped, etcd restored from the snapshot, then each node's files and packages, the control plane first, and
// every kubelet restarted (kubernetes.io/docs/tasks/administer-cluster/configure-upgrade-etcd, checked 2026-12-11).
// Each node marks itself restored, so a retry goes on from where the last stopped. Once every node is Ready at the
// release from before, the backup goes, and the upgrade with it.
func (w *RollbackWorker) restore(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, c clusters.Cluster, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, log runlog.Logger) error {
	up, err := w.store.upgrade(ctx, `cluster_id = $1 AND kind = 'upgrade' ORDER BY created_at DESC, id DESC LIMIT 1`, c.ID)
	if errors.Is(err, ErrNoRun) {
		return w.finishRestore(ctx, job, r, c, "There's no upgrade to roll back.", log)
	}
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Rolling %s back from Kubernetes %s to %s, as it was right before the upgrade: whatever changed in it since is lost.",
		c.Name, up.To, up.From))
	byNode := map[uuid.UUID][]Change{}
	changed := false
	for _, n := range up.Nodes {
		for _, st := range n.Stages {
			byNode[n.NodeID] = append(byNode[n.NodeID], st.Changes...)
			changed = changed || st.ID == StageUpgradeControlPlane && st.Status != StagePending
		}
	}
	failure := ""
	if changed {
		if failure, err = w.restoreNodes(ctx, c, up, byNode, signer, known, log); err != nil {
			return w.retryOrFail(ctx, job, err)
		}
	} else {
		log(uuid.Nil, runlog.Info, "The upgrade stopped before it changed anything, so there's nothing to restore, only its backups to remove.")
	}
	if failure == "" {
		w.removeBackups(ctx, c, byNode, signer, known, log)
	}
	return w.finishRestore(ctx, job, r, c, failure, log)
}

func (w *RollbackWorker) finishRestore(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, c clusters.Cluster, failure string,
	log runlog.Logger) error {
	if failure != "" {
		log(uuid.Nil, runlog.Error, failure)
	} else {
		log(uuid.Nil, runlog.Success, "Finished: every node is as it was right before the upgrade, and the upgrade is removed.")
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled an upgrade back", "cluster", c.Name, "rollback", r.ID, "failed", failure != "")
	return nil
}

// backupOf is where the node's backup from the upgrade is, as its backup stage recorded it.
func backupOf(changes []Change) string {
	for _, c := range changes {
		if c.Kind == ChangeBackup {
			return c.Path
		}
	}
	return ""
}

// restoreNodes logs in to every node and restores it from its backup: it checks every backup first, stops the
// workers' kubelets, so none is newer than the API server, restores the control plane, then the workers side by
// side, and waits for every node to be Ready at the release from before. It returns why it failed, and an error only
// for a bug.
func (w *RollbackWorker) restoreNodes(ctx context.Context, c clusters.Cluster, up UpgradeRun, byNode map[uuid.UUID][]Change, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, log runlog.Logger) (string, error) {
	conns := make([]*node, len(c.Nodes))
	defer func() {
		for _, conn := range conns {
			if conn != nil {
				conn.close()
			}
		}
	}()
	var failed []string
	var mu sync.Mutex
	each := func(list []nodes.Node, do func(i int, n nodes.Node) error) error {
		var g jobs.Group
		for _, n := range list {
			i := slices.IndexFunc(c.Nodes, func(cn nodes.Node) bool { return cn.ID == n.ID })
			g.Go(func() {
				if err := do(i, n); err != nil {
					log(n.ID, runlog.Error, prose.Sentence(err))
					mu.Lock()
					failed = append(failed, n.Name)
					mu.Unlock()
				}
			})
		}
		return g.Wait()
	}
	// Nothing changes until Velrod has logged in to every node and found each one's backup whole
	if bug := each(c.Nodes, func(i int, n nodes.Node) error {
		nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
		conn, err := connect(ctx, w.dial, remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}, signer, known[n.ID], nodeLog)
		if err != nil {
			return err
		}
		conns[i] = conn
		return conn.checkBackup(ctx, backupOf(byNode[n.ID]), n.Role == nodes.RoleControlPlane)
	}); bug != nil {
		return "", bug
	}
	if len(failed) > 0 {
		return fmt.Sprintf("Velrod changed nothing, since it couldn't use the backup of %s.", prose.JoinAnd(inOrder(c, failed))), nil
	}

	cp, workers := conns[0], c.Nodes[1:]
	// The Nodes the cluster has now, of which those the snapshot brings back, as a node removed since, go again; when
	// the API server doesn't say, none goes
	before, listed, err := cp.read(ctx, kubectl+" get nodes -o jsonpath='{.items[*].metadata.name}'")
	if err != nil {
		return "", err
	}
	if !listed || strings.TrimSpace(before) == "" {
		cp.log(runlog.Warning, "The API server didn't list the cluster's Nodes, so a Node the snapshot brings back of a node removed since stays.")
	}
	if bug := each(workers, func(i int, n nodes.Node) error {
		return conns[i].change(ctx, "if [ ! -e "+shellQuote(backupOf(byNode[n.ID])+"/restored")+" ]; then systemctl stop kubelet; fi", "")
	}); bug != nil {
		return "", bug
	}
	if len(failed) > 0 {
		return fmt.Sprintf("Velrod couldn't stop the kubelet on %s, so it left the cluster as it is.", prose.JoinAnd(inOrder(c, failed))), nil
	}
	if err := cp.restoreNode(ctx, c, backupOf(byNode[c.Nodes[0].ID]), true); err != nil {
		cp.log(runlog.Error, prose.Sentence(err))
		return fmt.Sprintf("Restoring %s failed, so the workers are left with their kubelets stopped. Roll back again to carry on.", c.Nodes[0].Name), nil
	}
	if bug := each(workers, func(i int, n nodes.Node) error {
		return conns[i].restoreNode(ctx, c, backupOf(byNode[n.ID]), false)
	}); bug != nil {
		return "", bug
	}
	if len(failed) > 0 {
		return fmt.Sprintf("Restoring %s failed. Roll back again to carry on.", prose.JoinAnd(inOrder(c, failed))), nil
	}

	log(uuid.Nil, runlog.Info, fmt.Sprintf("Waiting for every node to be Ready at Kubernetes %s.", up.From))
	if err := waitFor(ctx, readyTimeout, func() (string, error) {
		for _, n := range c.Nodes {
			if waiting, err := cp.notAt(ctx, n.Name, up.From); err != nil || waiting != "" {
				return n.Name + ": " + waiting, err
			}
		}
		return "", nil
	}); err != nil {
		return fmt.Sprintf("The nodes weren't all Ready at Kubernetes %s in time: %s. journalctl -u kubelet on the node says why.", up.From, prose.Sentence(err)), nil
	}
	after, _, err := cp.read(ctx, kubectl+" get nodes -o jsonpath='{.items[*].metadata.name}'")
	if err != nil {
		return "", err
	}
	if !listed || strings.TrimSpace(before) == "" {
		return "", nil
	}
	for name := range strings.FieldsSeq(after) {
		if !slices.Contains(strings.Fields(before), name) {
			cp.log(runlog.Info, fmt.Sprintf("The snapshot brought back the Node %s, which the cluster didn't have before the rollback, so it goes again.", name))
			if err := cp.change(ctx, kubectl+" delete node "+shellQuote(name)+" --ignore-not-found", ""); err != nil {
				return fmt.Sprintf("Velrod couldn't delete the Node %s, which the snapshot brought back.", name), nil
			}
		}
	}
	return "", nil
}

// checkBackup checks the node's backup has what restoring it takes: its files and packages, and on the control
// plane, etcd's snapshot and the etcdutl that restores it.
func (n *node) checkBackup(ctx context.Context, dir string, controlPlane bool) error {
	if dir == "" {
		return errors.New("the upgrade recorded no backup of the node")
	}
	files := []string{"files.tar.gz", "packages"}
	if controlPlane {
		files = append(files, "etcd.db", "etcdutl")
	}
	cmd := ""
	for _, f := range files {
		cmd += "test -s " + shellQuote(dir+"/"+f) + " && "
	}
	if _, ok, err := n.read(ctx, cmd+"true"); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("the backup in %s is gone, or part of it is", dir)
	}
	return nil
}

// The flags in etcd's static Pod that say which member it is, which a restored snapshot must keep
var etcdFlag = regexp.MustCompile(`--(name|initial-cluster|initial-advertise-peer-urls|data-dir)=(\S+)`)

// restoreNode puts the node back as its backup in dir has it, unless it's done that already: on the control plane,
// its static Pods stopped and etcd restored from the snapshot first; on every node, /etc/kubernetes, the kubelet's
// config and the apt sources, then CRI-O and the Kubernetes packages at their versions, and the kubelet restarted.
// What it replaces is kept in the backup, until the rollback is done.
func (n *node) restoreNode(ctx context.Context, c clusters.Cluster, dir string, controlPlane bool) error {
	if _, done, err := n.read(ctx, "test -e "+shellQuote(dir+"/restored")); err != nil || done {
		return err
	}
	replaced := dir + "/replaced"
	if err := n.change(ctx, "install -d -m 0700 "+shellQuote(replaced+"/manifests"), ""); err != nil {
		return err
	}
	if controlPlane {
		n.log(runlog.Info, "Stopping the control plane: the kubelet stops its static Pods once their manifests are moved out.")
		if err := n.change(ctx, `for f in /etc/kubernetes/manifests/*.yaml; do if [ -e "$f" ]; then mv -f "$f" `+shellQuote(replaced+"/manifests/")+`; fi; done`, ""); err != nil {
			return err
		}
		running := crictl(criSocket(c)) + " ps -q --name '^(etcd|kube-apiserver|kube-controller-manager|kube-scheduler)$'"
		if err := waitFor(ctx, readyTimeout, func() (string, error) {
			out, _, err := n.read(ctx, running)
			if strings.TrimSpace(out) != "" {
				return "the control plane's containers are still running", err
			}
			return "", err
		}); err != nil {
			return err
		}
	}
	if err := n.change(ctx, "systemctl stop kubelet", ""); err != nil {
		return err
	}
	if controlPlane {
		manifest, ok, err := n.read(ctx, "tar -xzOf "+shellQuote(dir+"/files.tar.gz")+" etc/kubernetes/manifests/etcd.yaml")
		if err != nil {
			return err
		}
		flags := map[string]string{}
		for _, m := range etcdFlag.FindAllStringSubmatch(manifest, -1) {
			flags[m[1]] = m[2]
		}
		if !ok || flags["name"] == "" || flags["initial-cluster"] == "" || flags["initial-advertise-peer-urls"] == "" || flags["data-dir"] == "" {
			return errors.New("the backup's etcd manifest doesn't say which member etcd is")
		}
		n.log(runlog.Info, "Restoring etcd from the snapshot, as the same member, with the etcdutl of the etcd that took it.")
		data := shellQuote(flags["data-dir"])
		if err := n.change(ctx, "if [ -e "+shellQuote(replaced+"/etcd")+" ]; then rm -rf "+data+"; else mv "+data+" "+shellQuote(replaced+"/etcd")+"; fi && "+
			shellQuote(dir+"/etcdutl")+" snapshot restore "+shellQuote(dir+"/etcd.db")+" --data-dir "+data+" --name "+shellQuote(flags["name"])+
			" --initial-cluster "+shellQuote(flags["initial-cluster"])+" --initial-advertise-peer-urls "+shellQuote(flags["initial-advertise-peer-urls"]), ""); err != nil {
			return err
		}
	}
	n.log(runlog.Info, "Putting back /etc/kubernetes, the kubelet's config and the apt sources from the backup.")
	if err := n.change(ctx, "if [ -e "+shellQuote(replaced+"/etc-kubernetes")+" ]; then rm -rf /etc/kubernetes; else mv /etc/kubernetes "+
		shellQuote(replaced+"/etc-kubernetes")+"; fi && tar -xzf "+shellQuote(dir+"/files.tar.gz")+" -C /", ""); err != nil {
		return err
	}
	if err := n.restorePackages(ctx, dir); err != nil {
		return err
	}
	if err := n.change(ctx, "systemctl daemon-reload && systemctl restart kubelet && touch "+shellQuote(dir+"/restored"), ""); err != nil {
		return err
	}
	if controlPlane {
		n.log(runlog.Info, "Waiting for the API server to answer, restored.")
		if err := waitFor(ctx, readyTimeout, func() (string, error) {
			if _, up, err := n.read(ctx, kubectl+" get --raw /readyz"); err != nil || !up {
				return "the API server doesn't answer", err
			}
			return "", nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// restorePackages installs CRI-O and the Kubernetes packages at the versions the backup lists, from the apt sources
// it put back, holding those that were held.
func (n *node) restorePackages(ctx context.Context, dir string) error {
	out, _, err := n.read(ctx, "cat "+shellQuote(dir+"/packages"))
	if err != nil {
		return err
	}
	var pinned, held []string
	crio := ""
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || len(f[2]) < 2 || f[2][1] != 'i' {
			continue
		}
		if f[0] == "cri-o" {
			crio = f[0] + "=" + f[1]
			continue
		}
		pinned = append(pinned, f[0]+"="+f[1])
		if f[2][0] == 'h' {
			held = append(held, f[0])
		}
	}
	if len(pinned) == 0 {
		return errors.New("the backup lists no Kubernetes packages")
	}
	n.log(runlog.Info, fmt.Sprintf("Putting back %s.", prose.JoinAnd(slices.DeleteFunc(append(slices.Clone(pinned), crio), func(p string) bool { return p == "" }))))
	if err := n.change(ctx, apt.Get+" update", ""); err != nil {
		return err
	}
	if crio != "" {
		if err := n.change(ctx, apt.Get+" install --allow-downgrades "+crio+" && systemctl restart crio", ""); err != nil {
			return err
		}
	}
	if err := n.change(ctx, apt.WaitForLock("apt-mark unhold "+strings.Join(kubernetesPackages, " ")), ""); err != nil {
		return err
	}
	if err := n.change(ctx, apt.Get+" install --allow-downgrades "+strings.Join(pinned, " "), ""); err != nil {
		return err
	}
	if len(held) == 0 {
		return nil
	}
	return n.change(ctx, apt.WaitForLock("apt-mark hold "+strings.Join(held, " ")), "")
}

// removeBackups removes, from each node, what the upgrade left once it's rolled back: its backup, the copies it kept of
// the apt sources it moved, and of a kubeconfig it renewed, each put back where it was. What's left only warns, since
// every node is as it was.
func (w *RollbackWorker) removeBackups(ctx context.Context, c clusters.Cluster, byNode map[uuid.UUID][]Change, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, log runlog.Logger) {
	var g jobs.Group
	for _, n := range c.Nodes {
		g.Go(func() {
			nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
			conn, err := connect(ctx, w.dial, remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}, signer, known[n.ID], nodeLog)
			if err != nil {
				nodeLog(runlog.Warning, "Velrod couldn't remove the upgrade's backup: "+prose.Sentence(err))
				return
			}
			defer conn.close()
			u := &undoer{node: conn}
			for _, change := range slices.Backward(byNode[n.ID]) {
				if change.Kind != ChangeBackup && change.Kind != ChangeFile && change.Kind != ChangeKubeconfig {
					continue
				}
				if err := u.undo(ctx, []recorded{{change: change}}); err != nil {
					nodeLog(runlog.Warning, "Velrod couldn't remove what the upgrade left: "+prose.Sentence(err))
				}
			}
		})
	}
	if bug := g.Wait(); bug != nil {
		log(uuid.Nil, runlog.Warning, prose.Sentence(bug))
	}
}
