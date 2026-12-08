package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// toUndoNode returns the node's changes from every setup it went through, its own or, for a node set up with its
// cluster, the cluster's, newest first, as toUndo does for the cluster.
func (s *Store) toUndoNode(ctx context.Context, nodeID uuid.UUID) ([]recorded, error) {
	undo, err := s.undoWhere(ctx, `st.node_id = $1`, nodeID)
	return undo[nodeID], err
}

// workNode rolls back a node's own setup, as kubeadm's docs remove a node (kubernetes.io/docs/setup/production-environment/
// tools/kubeadm/create-cluster-kubeadm, "Remove the node", checked 2026-12-08): it drains the node from the control
// plane, undoes what setup changed on it, kubeadm reset first, then deletes its Node. Each step that's done already,
// as on a retry, finds nothing to do.
func (w *RollbackWorker) workNode(ctx context.Context, job *river.Job[RollbackArgs], r rollback.Rollback, c clusters.Cluster, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, log runlog.Logger) error {
	i := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.ID == *r.NodeID })
	cp := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.Role == nodes.RoleControlPlane })
	if i == -1 || cp == -1 {
		// Deleted since it began, which takes the rollback with it
		return nil
	}
	n, controlPlane := c.Nodes[i], c.Nodes[cp]
	undo, err := w.store.toUndoNode(ctx, n.ID)
	if err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	log(uuid.Nil, runlog.Info, fmt.Sprintf("Rolling %s's setup back: draining it, undoing what setup changed on it, then deleting its Node from %s.", n.Name, c.Name))
	failure, err := w.removeNode(ctx, c, controlPlane, n, signer, known, undo, log)
	if err := firstErr(ctx.Err(), err); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	if failure != "" {
		log(uuid.Nil, runlog.Error, failure)
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, fmt.Sprintf("%s stays. Removing it again carries on from where this stopped.", n.Name))
		}
	} else {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: %s is as it was before setup, and no longer in %s.", n.Name, c.Name))
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, fmt.Sprintf("Removing %s next: first its checks roll back, undoing the fixes they ran.", n.Name))
		}
	}
	if err := w.store.finishRollback(ctx, job, r, failure); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	slog.Info("rolled setup back", "cluster", c.Name, "node", n.Name, "rollback", job.Args.RollbackID, "failed", failure != "")
	return nil
}

// removeNode drains n through the control plane, undoes its changes, and deletes its Node. It returns why it failed,
// if it did, and an error only when it couldn't record how it went.
func (w *RollbackWorker) removeNode(ctx context.Context, c clusters.Cluster, controlPlane, n nodes.Node, signer ssh.Signer,
	known map[uuid.UUID]ssh.PublicKey, undo []recorded, log runlog.Logger) (string, error) {
	cpLog := func(level runlog.Level, message string) { log(controlPlane.ID, level, message) }
	target := remote.Target{Address: controlPlane.Address, Port: controlPlane.SSHPort, User: controlPlane.SSHUser}
	cpLog(runlog.Info, fmt.Sprintf("Connecting to %s, the control plane, on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known[controlPlane.ID], cpLog)
	if err != nil {
		cpLog(runlog.Error, prose.Sentence(err))
		return fmt.Sprintf("Velrod couldn't log in to %s, the control plane, to drain %s and delete its Node.", controlPlane.Name, n.Name), nil
	}
	defer conn.close()

	// A Node with the node's name may be another server's, one that took the name while this one never joined or
	// after it left: only the one this server runs is drained and deleted
	k8s, found, failure, err := readNode(ctx, conn, c, controlPlane, n, cpLog)
	if failure != "" || err != nil {
		return failure, err
	}
	ours := false
	if !found {
		cpLog(runlog.Info, fmt.Sprintf("%s isn't in the cluster, so there's nothing to drain.", n.Name))
	} else {
		want, recorded := joinedAs(undo)
		if !recorded {
			// Joined before Velrod kept a record, or an earlier try undid the join with its record: the server says
			want, err = w.serverIdentity(ctx, n, signer, known[n.ID], log)
			if err != nil {
				return fmt.Sprintf("Velrod couldn't tell whether the Node named %s in %s runs on %s, so it stopped before changing anything. %s", n.Name, c.Name, n.Name, prose.Sentence(err)), nil
			}
		}
		ours = want.same(k8s)
		if !ours {
			cpLog(runlog.Warning, fmt.Sprintf("The Node named %s runs on another server, by the machine ID and system UUID it reports. Velrod leaves it, and undoes setup on %s alone.", n.Name, n.Name))
		} else {
			cpLog(runlog.Info, fmt.Sprintf("Draining %s: no new Pods go to it, and its Pods move to other nodes, all but those DaemonSets run there.", n.Name))
			drain := fmt.Sprintf("%s drain %s --ignore-daemonsets --delete-emptydir-data --force --timeout=%s", kubectl, shellQuote(n.Name), drainTimeout)
			if err := conn.change(ctx, drain, ""); err != nil {
				cpLog(runlog.Error, prose.Sentence(err))
				return fmt.Sprintf("Velrod couldn't drain %s, so it's left as it is, set up. The log says which Pods wouldn't leave; once they can, roll back again.", n.Name), nil
			}
		}
	}

	if len(undo) == 0 {
		log(n.ID, runlog.Info, "Setup changed nothing on the node, so there's nothing to undo.")
	} else {
		ok, err := w.rollBackNode(ctx, n, signer, known[n.ID], undo, log)
		if err != nil {
			return "", err
		}
		if !ok {
			if ours {
				return fmt.Sprintf("Rollback failed on %s. Its Node stays in %s, cordoned, so no new Pods go to it.", n.Name, c.Name), nil
			}
			return fmt.Sprintf("Rollback failed on %s.", n.Name), nil
		}
	}
	if !ours {
		return "", nil
	}

	// Another server could have taken the name while this one was reset, so the Node is read again before it goes
	again, found, failure, err := readNode(ctx, conn, c, controlPlane, n, cpLog)
	if failure != "" || err != nil {
		return failure, err
	}
	if found && !again.same(k8s) {
		cpLog(runlog.Warning, fmt.Sprintf("Another server took the name %s while Velrod reset this one, so its Node stays.", n.Name))
		return "", nil
	}
	if found {
		cpLog(runlog.Info, fmt.Sprintf("Deleting %s's Node from the cluster.", n.Name))
		if err := conn.change(ctx, kubectl+" delete node "+shellQuote(n.Name)+" --ignore-not-found", ""); err != nil {
			cpLog(runlog.Error, prose.Sentence(err))
			return fmt.Sprintf("%s is as it was before setup, but Velrod couldn't delete its Node from %s. Roll back again to delete it.", n.Name, c.Name), nil
		}
	}
	return "", nil
}

// readNode reads the Node with n's name from the control plane, and which server runs it. It returns why it failed, if
// the API server didn't answer, and an error only when it couldn't record how it went.
func readNode(ctx context.Context, conn *node, c clusters.Cluster, controlPlane, n nodes.Node, cpLog func(runlog.Level, string)) (identity, bool, string, error) {
	out, ok, err := conn.read(ctx, kubectl+" get node "+shellQuote(n.Name)+" -o json --ignore-not-found 2>&1")
	if err != nil {
		return identity{}, false, "", err
	}
	if !ok {
		cpLog(runlog.Error, "kubectl couldn't read the cluster's nodes: "+lastLine(out))
		return identity{}, false, fmt.Sprintf("Velrod couldn't tell whether %s is in %s: the API server didn't answer on %s.", n.Name, c.Name, controlPlane.Name), nil
	}
	if strings.TrimSpace(out) == "" {
		return identity{}, false, "", nil
	}
	var k kubeNode
	if err := json.Unmarshal([]byte(out), &k); err != nil {
		cpLog(runlog.Error, fmt.Sprintf("kubectl's answer for %s's Node didn't read as a Node: %v.", n.Name, err))
		return identity{}, false, fmt.Sprintf("Velrod couldn't tell whether %s is in %s.", n.Name, c.Name), nil
	}
	return k.identity(), true, "", nil
}

// joinedAs is the server a join recorded behind the node's Node, if one of its changes did.
func joinedAs(undo []recorded) (identity, bool) {
	for _, r := range undo {
		if r.change.Kind == ChangeJoin && r.change.MachineID != "" {
			return identity{r.change.MachineID, r.change.SystemUUID}, true
		}
	}
	return identity{}, false
}

// serverIdentity logs in to the node and reads its machine ID and system UUID, as its kubelet would report them.
func (w *RollbackWorker) serverIdentity(ctx context.Context, n nodes.Node, signer ssh.Signer, known ssh.PublicKey, log runlog.Logger) (identity, error) {
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s, to tell its Node from another server's.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		return identity{}, fmt.Errorf("couldn't log in to %s: %w", n.Name, err)
	}
	defer conn.close()
	// A server without firmware tables has no system UUID
	out, ok, err := conn.read(ctx, "cat /etc/machine-id && { cat /sys/class/dmi/id/product_uuid 2>/dev/null || true; }")
	if err != nil {
		return identity{}, err
	}
	lines := strings.Fields(out)
	if !ok || len(lines) == 0 {
		return identity{}, fmt.Errorf("couldn't read %s's machine ID", n.Name)
	}
	id := identity{machineID: lines[0]}
	if len(lines) > 1 {
		id.systemUUID = lines[1]
	}
	return id, nil
}

// identity is the server behind a Node, as its kubelet reports it in the Node's status: the server's machine ID, and
// the system UUID its firmware gives it, which tells apart cloned servers that share a machine ID.
type identity struct{ machineID, systemUUID string }

// same says whether a and b are one server. Both need a machine ID; system UUIDs count only when both have one, as a
// server without firmware tables has none.
func (a identity) same(b identity) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	if norm(a.machineID) == "" || norm(a.machineID) != norm(b.machineID) {
		return false
	}
	return norm(a.systemUUID) == "" || norm(b.systemUUID) == "" || norm(a.systemUUID) == norm(b.systemUUID)
}

// kubeNode is the part of a Node that says which server runs it.
type kubeNode struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		NodeInfo struct {
			MachineID  string `json:"machineID"`
			SystemUUID string `json:"systemUUID"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

func (k kubeNode) identity() identity {
	return identity{k.Status.NodeInfo.MachineID, k.Status.NodeInfo.SystemUUID}
}
