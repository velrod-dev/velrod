package setup

import (
	"context"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// Where each node keeps its backup from the latest upgrade, readable by root alone, as the snapshot holds every Secret
	backupsDir = "/var/lib/velrod/upgrade-backups"

	// The etcd client certificate kubeadm makes for health checks, which etcdctl takes the snapshot with
	etcdctlTLS = "--endpoints=https://127.0.0.1:2379 --cacert=/etc/kubernetes/pki/etcd/ca.crt " +
		"--cert=/etc/kubernetes/pki/etcd/healthcheck-client.crt --key=/etc/kubernetes/pki/etcd/healthcheck-client.key"

	// The kubelet's own files, which kubeadm upgrade rewrites, and which go back with the rest of a backup
	kubeletConfig = "/var/lib/kubelet/config.yaml"
	kubeletFlags  = "/var/lib/kubelet/kubeadm-flags.env"

	// cordonMark marks a Node the upgrade cordons, so a try after one that stopped part way still lets Pods back on it
	cordonMark = "velrod.dev/upgrade-cordoned"
)

// The apt sources of Kubernetes' and CRI-O's repositories, one minor version each, as grep -E and Go find the version
var (
	kubernetesSource = repoSource{grep: `pkgs\.k8s\.io/core:/stable:/v[0-9]+\.[0-9]+/`, version: regexp.MustCompile(`(pkgs\.k8s\.io/core:/stable:/v)[0-9]+\.[0-9]+/`)}
	crioSource       = repoSource{grep: `isv:/cri-o:/stable:/v[0-9]+\.[0-9]+/`, version: regexp.MustCompile(`(isv:/cri-o:/stable:/v)[0-9]+\.[0-9]+/`)}
)

type repoSource struct {
	grep    string
	version *regexp.Regexp
}

// files lists the apt source files that name the repository, of those apt reads, which leaves out the backups of them
// Velrod keeps beside them.
func (r repoSource) files(ctx context.Context, n *node) ([]string, error) {
	out, _, err := n.read(ctx, "grep -rlsE "+remote.Quote(r.grep)+" --include='*.list' --include='*.sources' /etc/apt/sources.list /etc/apt/sources.list.d")
	return strings.Fields(out), err
}

// runStage runs one stage of the upgrade on r's node, and returns what it changed there, including on failure.
func (u *upgrade) runStage(ctx context.Context, r stageRun, stage string) ([]Change, error) {
	s := &stageChanges{node: r.conn, suffix: ".velrod-" + r.runID.String()[:8]}
	var err error
	switch stage {
	case StageBackup:
		err = u.backUp(ctx, s, r)
	case StageUpgradeControlPlane:
		err = u.upgradeControlPlane(ctx, s, r)
	case StageUpgradeNode:
		err = u.upgradeNode(ctx, s)
	case StageKubelet:
		err = u.upgradeKubelet(ctx, s, r)
	default:
		err = fmt.Errorf("unknown stage %q", stage)
	}
	return s.changes, err
}

// backUp keeps what the upgrade changes on the node, as it is before, for rolling the upgrade back: on the control
// plane, a snapshot of etcd taken with the etcdctl of the etcd that runs, and that etcd's etcdutl, which restores it
// (kubernetes.io/docs/tasks/administer-cluster/configure-upgrade-etcd, checked 2026-12-11); on every node,
// /etc/kubernetes, the kubelet's config, the apt sources of Kubernetes and CRI-O, and their packages' versions. Only
// the latest upgrade can be rolled back, so another's backup goes.
func (u *upgrade) backUp(ctx context.Context, s *stageChanges, r stageRun) error {
	name := r.runID.String()[:8]
	dir := path.Join(backupsDir, name)
	parents := []string{path.Dir(backupsDir), backupsDir}
	existing, err := s.existing(ctx, parents)
	if err != nil {
		return err
	}
	// Recorded first, so a backup stopped part way is removed with the rest
	s.changes = append(s.changes, Change{Kind: ChangeBackup, Path: dir, Files: without(parents, existing)})
	if err := s.change(ctx, "install -d -m 0700 "+quoteAll(parents)+" && find "+backupsDir+" -mindepth 1 -maxdepth 1 ! -name "+name+
		" -exec rm -rf {} + && rm -rf "+remote.Quote(dir)+" && install -d -m 0700 "+remote.Quote(dir), ""); err != nil {
		return err
	}
	if r.node.Role == nodes.RoleControlPlane {
		s.log(runlog.Info, "Taking a snapshot of etcd, with the etcdctl and etcdutl of the etcd that runs, which restoring it needs.")
		bin := "/proc/$(pgrep -xo etcd)/root/usr/local/bin/"
		if err := s.change(ctx, "cp "+bin+"etcdctl "+bin+"etcdutl "+remote.Quote(dir), ""); err != nil {
			return err
		}
		snapshot := remote.Quote(dir + "/etcd.db")
		if err := s.change(ctx, remote.Quote(dir+"/etcdctl")+" "+etcdctlTLS+" snapshot save "+snapshot+" && chmod 0600 "+snapshot, ""); err != nil {
			return err
		}
		if err := s.change(ctx, remote.Quote(dir+"/etcdutl")+" --write-out=table snapshot status "+snapshot, ""); err != nil {
			return err
		}
	}
	sources, err := kubernetesSource.files(ctx, s.node)
	if err != nil {
		return err
	}
	crio, err := crioSource.files(ctx, s.node)
	if err != nil {
		return err
	}
	// kubeadm's own leftovers in /etc/kubernetes/tmp aren't the node's state
	files := slices.Concat([]string{"/etc/kubernetes", kubeletConfig, kubeletFlags}, sources, crio)
	if err := s.change(ctx, "umask 077 && cd / && tar -czf "+remote.Quote(dir+"/files.tar.gz")+" --exclude=etc/kubernetes/tmp $(for f in "+
		quoteAll(files)+`; do [ -e "$f" ] && echo "${f#/}"; done)`, ""); err != nil {
		return err
	}
	if err := s.change(ctx, listPackages(slices.Concat(kubernetesPackages, []string{"cri-o"}))+" > "+remote.Quote(dir+"/packages")+
		"; cat "+remote.Quote(dir+"/packages"), ""); err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Backed up %s, which rolling the upgrade back restores.", prose.JoinAnd(files)))
	return nil
}

// upgradeControlPlane upgrades kubeadm on the control plane, then the control plane with kubeadm upgrade apply, which
// renews its certificates, and with one control plane, upgrades CoreDNS and kube-proxy too. A copy of the admin
// kubeconfig setup gave the SSH user is renewed with it, unless it's been changed since.
func (u *upgrade) upgradeControlPlane(ctx context.Context, s *stageChanges, r stageRun) error {
	if err := u.upgradeKubeadm(ctx, s, "kubeadm"); err != nil {
		return err
	}
	renew := false
	if u.cluster.KubectlForSSHUser {
		var err error
		if renew, err = s.sameAsAdminConf(ctx, r.node.SSHUser); err != nil {
			return err
		}
	}
	s.log(runlog.Info, "Checking the upgrade with kubeadm upgrade plan, as kubeadm's docs do first.")
	if err := s.change(ctx, "kubeadm upgrade plan v"+u.To, ""); err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Upgrading the control plane to Kubernetes %s with kubeadm upgrade apply. The API server restarts as it goes.", u.To))
	change := Change{Kind: ChangeUpgrade, Name: "kubeadm upgrade apply", Value: u.To, Previous: u.From}
	if err := s.change(ctx, "kubeadm upgrade apply v"+u.To+" --yes", ""); err != nil {
		return err
	}
	s.changes = append(s.changes, change)
	if renew {
		return s.giveKubeconfig(ctx, r.node.SSHUser)
	}
	return nil
}

// upgradeNode upgrades kubeadm and kubectl on a worker, then the kubelet's config with kubeadm upgrade node.
func (u *upgrade) upgradeNode(ctx context.Context, s *stageChanges) error {
	if err := u.upgradeKubeadm(ctx, s, "kubeadm", "kubectl"); err != nil {
		return err
	}
	s.log(runlog.Info, "Upgrading the kubelet's config with kubeadm upgrade node.")
	if err := s.change(ctx, "kubeadm upgrade node", ""); err != nil {
		return err
	}
	s.changes = append(s.changes, Change{Kind: ChangeUpgrade, Name: "kubeadm upgrade node", Value: u.To, Previous: u.From})
	return nil
}

// upgradeKubeadm points apt at the target's minor version and upgrades the packages names to the target release.
func (u *upgrade) upgradeKubeadm(ctx context.Context, s *stageChanges, names ...string) error {
	if err := s.moveRepo(ctx, kubernetesSource, minorOf(u.To)); err != nil {
		return err
	}
	if _, err := s.useKubernetesRepo(ctx, u.To); err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Upgrading %s to %s.", prose.JoinAnd(names), u.To))
	return s.upgradeHeld(ctx, u.To, names...)
}

// upgradeKubelet drains the node, upgrades CRI-O with a minor version, and the kubelet, with kubectl on the control
// plane, restarts the kubelet, waits for the node to be Ready at the release, and lets Pods back on it. A node that
// someone cordoned before stays cordoned; the upgrade marks its own cordon, which a later try lifts. Drained one at a time, Pods leave as PodDisruptionBudgets allow; all at
// once, they're deleted, since there's nowhere for them to go (kubernetes.io/docs/tasks/administer-cluster/
// safely-drain-node, checked 2026-12-11).
func (u *upgrade) upgradeKubelet(ctx context.Context, s *stageChanges, r stageRun) error {
	name := r.node.Name
	cp, err := u.cp.on(ctx, s.log)
	if err != nil {
		return fmt.Errorf("couldn't log in to %s to drain %s: %w", u.cp.node.Name, name, err)
	}
	kept, err := cp.cordonedBefore(ctx, name)
	if err != nil {
		return err
	}
	uncordon := kubectl + " uncordon " + remote.Quote(name) + " && " + kubectl + " annotate node " + remote.Quote(name) + " " + cordonMark + "-"
	if !kept {
		if err := cp.change(ctx, kubectl+" annotate node "+remote.Quote(name)+" "+cordonMark+"=true --overwrite", ""); err != nil {
			return err
		}
	}
	drain := kubectl + " drain " + remote.Quote(name) + " --ignore-daemonsets --delete-emptydir-data --timeout=" + drainTimeout.String()
	if u.Mode == UpgradeAllAtOnce {
		drain += " --disable-eviction"
	}
	s.log(runlog.Info, fmt.Sprintf("Draining %s: no new Pods go to it, and its Pods move to other nodes, all but those DaemonSets run there.", name))
	if err := cp.change(ctx, drain, ""); err != nil {
		if !kept {
			_ = cp.change(context.WithoutCancel(ctx), uncordon, "")
		}
		return fmt.Errorf("couldn't drain %s, so it's left as it was, at Kubernetes %s. The log says which Pods wouldn't leave; once they can, "+
			"start the upgrade again", name, u.From)
	}
	if u.cluster.ContainerRuntime == clusters.RuntimeCRIO {
		if err := u.upgradeCRIO(ctx, s); err != nil {
			return err
		}
	}
	names := []string{"kubelet"}
	if r.node.Role == nodes.RoleControlPlane {
		names = append(names, "kubectl")
	}
	s.log(runlog.Info, fmt.Sprintf("Upgrading %s to %s.", prose.JoinAnd(names), u.To))
	if err := s.upgradeHeld(ctx, u.To, names...); err != nil {
		return err
	}
	if err := s.change(ctx, "systemctl daemon-reload && systemctl restart kubelet", ""); err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Waiting for %s to be Ready at Kubernetes %s.", name, u.To))
	if err := waitFor(ctx, readyTimeout, func() (string, error) { return cp.notAt(ctx, name, u.To) }); err != nil {
		return fmt.Errorf("%s wasn't Ready at Kubernetes %s in time: %w; journalctl -u kubelet on the node says why", name, u.To, err)
	}
	if kept {
		s.log(runlog.Info, fmt.Sprintf("%s stays cordoned, as it was before the upgrade.", name))
	} else if err := cp.change(ctx, uncordon, ""); err != nil {
		return err
	}
	// kubeadm's docs leave clearing its backups to whoever upgrades; Velrod's own is what rolls the upgrade back
	return s.change(ctx, "rm -rf /etc/kubernetes/tmp/kubeadm-backup-* /etc/kubernetes/tmp/kubeadm-kubelet-config-*", "")
}

// upgradeCRIO moves CRI-O to the target's minor version, which its own follow, when it's on another: from its
// project's repository for that minor version, restarting it.
func (u *upgrade) upgradeCRIO(ctx context.Context, s *stageChanges) error {
	installed, err := s.aptPackages(ctx, "cri-o")
	if err != nil {
		return err
	}
	minor := minorOf(u.To)
	if minorOf(installed["cri-o"]) != minor {
		if err := s.moveRepo(ctx, crioSource, minor); err != nil {
			return err
		}
		s.log(runlog.Info, fmt.Sprintf("Upgrading CRI-O to %s, as its minor versions follow Kubernetes'.", minor))
		if err := s.change(ctx, apt.Update, ""); err != nil {
			return err
		}
		if err := s.apt(ctx, "install cri-o"); err != nil {
			return err
		}
	}
	// Installed, it runs once restarted, which a try that stopped part way may not have done
	if running, err := s.runningCRIO(ctx); err != nil || minorOf(running) == minor {
		return err
	}
	if err := s.change(ctx, "systemctl restart crio", ""); err != nil {
		return err
	}
	if _, ok, err := s.read(ctx, "test -S /var/run/crio/crio.sock"); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("CRI-O isn't listening on /var/run/crio/crio.sock after restarting; journalctl -u crio says why")
	}
	return nil
}

// runningCRIO is the release of the CRI-O that runs, like 1.37.5, empty when it doesn't answer.
func (s *stageChanges) runningCRIO(ctx context.Context) (string, error) {
	out, _, err := s.read(ctx, crictl(crioSocket)+" version 2>/dev/null")
	for line := range strings.SplitSeq(out, "\n") {
		if version, ok := strings.CutPrefix(strings.TrimSpace(line), "RuntimeVersion:"); ok {
			return strings.TrimSpace(version), err
		}
	}
	return "", err
}

// moveRepo points each apt source of the repository at the minor version, in whichever file it is, keeping a backup of
// each file it changes. The repositories sign every minor version with the same key (pkgs.k8s.io and CRI-O's, 1.36
// and 1.37, checked 2026-12-11).
func (s *stageChanges) moveRepo(ctx context.Context, r repoSource, minor string) error {
	files, err := r.files(ctx, s.node)
	if err != nil {
		return err
	}
	for _, f := range files {
		content, _, err := s.read(ctx, "cat "+remote.Quote(f))
		if err != nil {
			return err
		}
		if moved := r.version.ReplaceAllString(content, "${1}"+minor+"/"); moved != content {
			s.log(runlog.Info, fmt.Sprintf("Pointing %s at the %s repository.", f, minor))
			if err := s.write(ctx, f, moved, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// upgradeHeld moves the held packages names to release, as kubeadm's upgrade docs do: releasing the hold, installing
// the release, and holding it again.
func (s *stageChanges) upgradeHeld(ctx context.Context, release string, names ...string) error {
	pinned, err := s.pinned(ctx, release, names...)
	if err != nil {
		return err
	}
	if err := s.change(ctx, apt.WaitForLock("apt-mark unhold "+strings.Join(names, " ")), ""); err != nil {
		return err
	}
	if err := s.apt(ctx, "install --allow-downgrades "+strings.Join(pinned, " ")); err != nil {
		return err
	}
	if err := s.hold(ctx, names...); err != nil {
		return err
	}
	return s.checkHeldAt(ctx, release, names...)
}

// sameKubeconfig is a command that succeeds when the kubeconfig at path is the one at admin, but for the certificate and
// key in it: a copy from before those were renewed is still a copy, as when what renewed them stopped before it gave a new one.
func sameKubeconfig(admin, path string) string {
	rest := ` <(grep -vE '^ *client-(certificate|key)-data:' `
	return "[ -f " + remote.Quote(path) + " ] && cmp -s" + rest + admin + ")" + rest + remote.Quote(path) + ")"
}

// sameAsAdminConf is whether user's kubeconfig is still the copy of the admin kubeconfig setup gave it.
func (s *stageChanges) sameAsAdminConf(ctx context.Context, user string) (bool, error) {
	out, ok, err := s.read(ctx, "getent passwd "+remote.Quote(user)+" | cut -d: -f6")
	if err != nil || !ok || strings.TrimSpace(out) == "" {
		return false, err
	}
	_, same, err := s.read(ctx, sameKubeconfig(adminConf, path.Join(strings.TrimSpace(out), ".kube", "config")))
	return same, err
}

// on is the control plane's login, logging to log, for kubectl about another node, which runs beside other nodes'.
func (cp *controlPlane) on(ctx context.Context, log func(runlog.Level, string)) (*node, error) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if err := cp.login(ctx); err != nil {
		return nil, err
	}
	return &node{s: limited{cp.conn.s, cp.sessions}, sudo: cp.conn.sudo, log: log}, nil
}

// limited runs its login's commands, at most as many at once as sessions holds, below the 10 sessions an SSH
// server takes at once, as OpenSSH's MaxSessions has it.
type limited struct {
	session
	sessions chan struct{}
}

func (l limited) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	select {
	case l.sessions <- struct{}{}:
	case <-ctx.Done():
		return remote.Output{}, ctx.Err()
	}
	defer func() { <-l.sessions }()
	return l.session.Run(ctx, cmd, stdin)
}

// cordonedBefore is whether someone cordoned the node before the upgrade: cordoned, so the scheduler puts no new Pods on
// it, without the upgrade's mark.
func (n *node) cordonedBefore(ctx context.Context, name string) (bool, error) {
	out, ok, err := n.read(ctx, kubectl+" get node "+remote.Quote(name)+` -o jsonpath='{.spec.unschedulable}|{.metadata.annotations.`+
		strings.ReplaceAll(cordonMark, ".", `\.`)+"}' 2>&1")
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("couldn't read %s's Node: %s", name, remote.LastLine(out))
	}
	cordoned, marked, _ := strings.Cut(strings.TrimSpace(out), "|")
	return cordoned == "true" && marked == "", nil
}

// notAt says what keeps the node from being Ready at the release, or nothing once it is.
func (n *node) notAt(ctx context.Context, name, release string) (string, error) {
	var k kubeNode
	if err := n.readJSON(ctx, kubectl+" get node "+remote.Quote(name)+" -o json", &k); err != nil {
		return err.Error(), nil
	}
	switch kubelet := k.Status.NodeInfo.KubeletVersion; {
	case kubelet != "v"+release:
		return fmt.Sprintf("its kubelet reports %s", kubelet), nil
	case !k.ready():
		return "it isn't Ready", nil
	}
	return "", nil
}
