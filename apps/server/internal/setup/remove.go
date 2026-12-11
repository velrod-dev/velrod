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
	if n.Connected {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Removing %s from %s, as kubeadm removes a node: draining it, resetting it with kubeadm reset, then deleting its Node. "+
			"It came with the cluster, so its packages, runtime and settings stay as they are.", n.Name, c.Name))
	} else {
		log(uuid.Nil, runlog.Info, fmt.Sprintf("Rolling %s's setup back: draining it, undoing what setup changed on it, then deleting its Node from %s.", n.Name, c.Name))
	}
	failure, err := w.removeNode(ctx, c, controlPlane, n, signer, known, undo, log)
	if err := firstErr(ctx.Err(), err); err != nil {
		return w.retryOrFail(ctx, job, err)
	}
	if failure != "" {
		log(uuid.Nil, runlog.Error, failure)
		if r.ThenDelete {
			log(uuid.Nil, runlog.Info, fmt.Sprintf("%s stays. Removing it again carries on from where this stopped.", n.Name))
		}
	} else if n.Connected {
		log(uuid.Nil, runlog.Success, fmt.Sprintf("Finished: %s is no longer in %s, and Velrod removes it from its records.", n.Name, c.Name))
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
		ours = want.Same(k8s)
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

	ok := true
	switch {
	// It came with the cluster: what it was before it joined was never recorded, so it leaves as kubeadm removes a node.
	// A Node of another server's with its name means this server isn't in the cluster under it, and stays as it is.
	case n.Connected && (ours || !found):
		ok, err = w.leaveCluster(ctx, c, n, signer, known[n.ID], log)
	case n.Connected:
	case len(undo) == 0:
		log(n.ID, runlog.Info, "Setup changed nothing on the node, so there's nothing to undo.")
	default:
		ok, err = w.rollBackNode(ctx, n, signer, known[n.ID], undo, log)
	}
	if err != nil {
		return "", err
	}
	if !ok {
		if ours {
			return fmt.Sprintf("Rollback failed on %s. Its Node stays in %s, cordoned, so no new Pods go to it.", n.Name, c.Name), nil
		}
		return fmt.Sprintf("Rollback failed on %s.", n.Name), nil
	}
	if !ours {
		return "", nil
	}

	// Another server could have taken the name while this one was reset, so the Node is read again before it goes
	again, found, failure, err := readNode(ctx, conn, c, controlPlane, n, cpLog)
	if failure != "" || err != nil {
		return failure, err
	}
	if found && !again.Same(k8s) {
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
func readNode(ctx context.Context, conn *node, c clusters.Cluster, controlPlane, n nodes.Node, cpLog func(runlog.Level, string)) (nodes.Identity, bool, string, error) {
	out, ok, err := conn.read(ctx, kubectl+" get node "+shellQuote(n.Name)+" -o json --ignore-not-found 2>&1")
	if err != nil {
		return nodes.Identity{}, false, "", err
	}
	if !ok {
		cpLog(runlog.Error, "kubectl couldn't read the cluster's nodes: "+lastLine(out))
		return nodes.Identity{}, false, fmt.Sprintf("Velrod couldn't tell whether %s is in %s: the API server didn't answer on %s.", n.Name, c.Name, controlPlane.Name), nil
	}
	if strings.TrimSpace(out) == "" {
		return nodes.Identity{}, false, "", nil
	}
	var k kubeNode
	if err := json.Unmarshal([]byte(out), &k); err != nil {
		cpLog(runlog.Error, fmt.Sprintf("kubectl's answer for %s's Node didn't read as a Node: %v.", n.Name, err))
		return nodes.Identity{}, false, fmt.Sprintf("Velrod couldn't tell whether %s is in %s.", n.Name, c.Name), nil
	}
	return k.identity(), true, "", nil
}

// leaveCluster logs in to a node a connected cluster came with and resets it with kubeadm reset, as kubeadm removes a
// node, keeping what it came with. It says why it failed in the log, and returns an error only when it couldn't record
// how it went.
func (w *RollbackWorker) leaveCluster(ctx context.Context, c clusters.Cluster, n nodes.Node, signer ssh.Signer, known ssh.PublicKey,
	log runlog.Logger) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		nodeLog(runlog.Error, prose.Sentence(err))
		return false, nil
	}
	defer conn.close()
	if err := (&undoer{node: conn}).leave(ctx, criSocket(c)); err != nil {
		nodeLog(runlog.Error, prose.Sentence(err))
		return false, nil
	}
	nodeLog(runlog.Success, "Reset with kubeadm reset: the node has left the cluster, and its packages, runtime and settings stay as they were.")
	return true, nil
}

// joinedAs is the server a join recorded behind the node's Node, if one of its changes did.
func joinedAs(undo []recorded) (nodes.Identity, bool) {
	for _, r := range undo {
		if r.change.Kind == ChangeJoin && r.change.MachineID != "" {
			return nodes.Identity{MachineID: r.change.MachineID, SystemUUID: r.change.SystemUUID}, true
		}
	}
	return nodes.Identity{}, false
}

// serverIdentity logs in to the node and reads its machine ID and system UUID, as its kubelet would report them.
func (w *RollbackWorker) serverIdentity(ctx context.Context, n nodes.Node, signer ssh.Signer, known ssh.PublicKey, log runlog.Logger) (nodes.Identity, error) {
	nodeLog := func(level runlog.Level, message string) { log(n.ID, level, message) }
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
	nodeLog(runlog.Info, fmt.Sprintf("Connecting to %s on port %d as %s, to tell its Node from another server's.", target.Address, target.Port, target.User))
	conn, err := connect(ctx, w.dial, target, signer, known, nodeLog)
	if err != nil {
		return nodes.Identity{}, fmt.Errorf("couldn't log in to %s: %w", n.Name, err)
	}
	defer conn.close()
	out, ok, err := conn.read(ctx, nodes.IdentityCommand)
	if err != nil {
		return nodes.Identity{}, err
	}
	id, read := nodes.ParseIdentity(out)
	if !ok || !read {
		return nodes.Identity{}, fmt.Errorf("couldn't read %s's machine ID", n.Name)
	}
	return id, nil
}

// kubeNode is what Velrod reads of a Node: which server runs it, at which release, and whether it's ready for Pods.
type kubeNode struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Unschedulable bool        `json:"unschedulable"`
		Taints        []nodeTaint `json:"taints"`
	} `json:"spec"`
	Status struct {
		Conditions []nodeCondition `json:"conditions"`
		NodeInfo   struct {
			MachineID      string `json:"machineID"`
			SystemUUID     string `json:"systemUUID"`
			KubeletVersion string `json:"kubeletVersion"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

type nodeTaint struct {
	Effect string `json:"effect"`
}

type nodeCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

func (k kubeNode) identity() nodes.Identity {
	return nodes.Identity{MachineID: k.Status.NodeInfo.MachineID, SystemUUID: k.Status.NodeInfo.SystemUUID}
}

func (k kubeNode) ready() bool {
	return slices.Contains(k.Status.Conditions, nodeCondition{Type: "Ready", Status: "True"})
}

// takesWorkloads is whether the scheduler puts Pods on the Node that don't tolerate a taint: it isn't cordoned, and
// no taint keeps them off it, as kubeadm's keeps them off a control plane.
func (k kubeNode) takesWorkloads() bool {
	return !k.Spec.Unschedulable && !slices.ContainsFunc(k.Spec.Taints, func(t nodeTaint) bool {
		return t.Effect == "NoSchedule" || t.Effect == "NoExecute"
	})
}
