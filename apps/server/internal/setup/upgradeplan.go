package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"golang.org/x/mod/semver"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// UpgradeMode is how an upgrade takes the workers, once the control plane is upgraded.
type UpgradeMode string

const (
	// UpgradeOneAtATime drains each worker in turn, so its workloads move to the other nodes
	UpgradeOneAtATime UpgradeMode = "one-at-a-time"
	// UpgradeAllAtOnce upgrades every worker at once, which stops the workloads until it's done
	UpgradeAllAtOnce UpgradeMode = "all-at-once"
)

// UpgradePlan is what upgrading a cluster's Kubernetes would do, and what stands in its way.
type UpgradePlan struct {
	// Release is the one the API server runs, like 1.37.3, empty when Velrod couldn't read it
	Release string
	// Target is the release an upgrade goes to, as the version skew policy has it: the newest patch release of the
	// cluster's minor version, then once it runs that, the next minor version's; empty when it's up to date or unread
	Target string
	// Nodes are the cluster's, control planes first, each with the release its kubelet runs
	Nodes []UpgradeNode
	// Problems say what keeps Velrod from upgrading the cluster now, each a sentence
	Problems []string
	// Warnings say what an upgrade does to the cluster's workloads, in both modes or in one
	Warnings []UpgradeWarning
}

// UpgradeNode is one of the cluster's nodes, as an upgrade would find it.
type UpgradeNode struct {
	ID   uuid.UUID
	Name string
	Role nodes.Role
	// Kubelet is the release its kubelet runs, like 1.37.3, empty until Velrod reads it
	Kubelet string
}

// UpgradeWarning is something an upgrade does that people should know before they start one.
type UpgradeWarning struct {
	// Mode is the mode it's about, empty for both
	Mode    UpgradeMode
	Message string
}

const (
	// planTimeout bounds reading a plan: logging in to every node at once, which gives up after 15 s, then each read,
	// kubectl's after 10 s and downloads' once they stall
	planTimeout = time.Minute
	// upgradeRoom is the space an upgrade needs free on a node, besides the control plane's two copies of etcd's data,
	// its snapshot and kubeadm's backup: the lab's new control plane images came to 155 MB as pulled, with the packages
	upgradeRoom = 1 << 30
)

// What node statuses say of a node, after its name, in a problem that keeps an upgrade from starting
var statusPhrases = map[nodes.Status]string{
	nodes.StatusNotChecked:     "not checked yet",
	nodes.StatusChecking:       "being checked",
	nodes.StatusChecksFailed:   "failing the checks",
	nodes.StatusChecked:        "checked but not set up",
	nodes.StatusSettingUp:      "being set up",
	nodes.StatusSetupFailed:    "left part way by a failed setup",
	nodes.StatusUpgrading:      "being upgraded",
	nodes.StatusUpgradeFailed:  "left part way by a failed upgrade",
	nodes.StatusRollingBack:    "being rolled back",
	nodes.StatusRollbackFailed: "left part way by a failed rollback",
}

// Upgrades plans and runs upgrades of clusters' Kubernetes.
type Upgrades struct {
	access
}

// NewUpgrades returns Upgrades that record runs in store and log in to nodes with the key keys gives.
func NewUpgrades(store *Store, clusters ClusterGetter, keys SignerSource) *Upgrades {
	return &Upgrades{newAccess(store, clusters, keys)}
}

// Plan reads the cluster from its nodes, changing nothing, and says what upgrading it would do: the release it goes
// to, what keeps it from starting, and what it does to the workloads. It returns ErrClusterNotFound for an unknown
// cluster, and an error when Velrod's own SSH key or records can't be read.
func (u *Upgrades) Plan(ctx context.Context, clusterID uuid.UUID) (UpgradePlan, error) {
	c, err := u.clusters.Get(ctx, clusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return UpgradePlan{}, ErrClusterNotFound
	}
	if err != nil {
		return UpgradePlan{}, err
	}
	var p UpgradePlan
	for _, n := range c.Nodes {
		p.Nodes = append(p.Nodes, UpgradeNode{ID: n.ID, Name: n.Name, Role: n.Role})
	}
	// Velrod's own records first: it reads no node of a cluster it isn't done with
	if unfinished, err := u.store.rollbackFailed(ctx, u.store.pool, c.ID); err != nil {
		return UpgradePlan{}, err
	} else if unfinished {
		p.Problems = []string{"Rolling the upgrade back failed part way. Roll it back again to carry on from where it stopped."}
		return p, nil
	}
	if failed, err := u.store.failedUpgrade(ctx, u.store.pool, c.ID); err != nil {
		return UpgradePlan{}, err
	} else if failed.ID != uuid.Nil {
		p.Problems = []string{upgradeProblem(failed)}
		return p, nil
	}
	if p.Problems = recordProblems(c); len(p.Problems) > 0 {
		return p, nil
	}
	outdated, err := u.store.gatewayOutdated(ctx, c.ID)
	if err != nil {
		return UpgradePlan{}, err
	}
	tied, err := volumes.Tied(ctx, u.store.pool, c.ID)
	if err != nil {
		return UpgradePlan{}, err
	}
	signer, known, err := u.credentials(ctx, c.ID)
	if err != nil {
		return UpgradePlan{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, planTimeout)
	defer cancel()
	err = u.read(ctx, c, signer, known, &p)
	if p.Target != "" && outdated {
		p.Warnings = append(p.Warnings, UpgradeWarning{Message: "Public traffic comes in through an Envoy Gateway and cert-manager from an older Velrod. " +
			"Update them first, under Public traffic, so they support the release you upgrade to."})
	}
	if p.Target != "" && len(tied) > 0 {
		p.Warnings = append(p.Warnings, UpgradeWarning{Mode: UpgradeOneAtATime, Message: fmt.Sprintf("%s %s data in a volume, which one replica "+
			"at a time can use, so %s while the node it's on is upgraded.",
			prose.JoinAnd(tied), prose.Agree(len(tied), "keeps its", "keep their"), prose.Agree(len(tied), "it stops", "each stops"))})
	}
	return p, err
}

// recordProblems says what in Velrod's own records keeps the cluster from an upgrade: it isn't set up, or nodes that
// aren't, one problem for the nodes of each status.
func recordProblems(c clusters.Cluster) []string {
	if !c.SetUp {
		return []string{"The cluster isn't set up yet, so there's nothing to upgrade."}
	}
	byStatus := map[string][]string{}
	var order []string
	for _, n := range c.Nodes {
		phrase := statusPhrases[n.Status]
		if n.Removing {
			phrase = "being removed"
		} else if n.Status == nodes.StatusSetUp {
			continue
		}
		if _, seen := byStatus[phrase]; !seen {
			order = append(order, phrase)
		}
		byStatus[phrase] = append(byStatus[phrase], n.Name)
	}
	var problems []string
	for _, phrase := range order {
		names := byStatus[phrase]
		problems = append(problems, fmt.Sprintf("%s %s %s, and Velrod upgrades a cluster once every node is set up.",
			prose.JoinAnd(names), prose.Agree(len(names), "is", "are"), phrase))
	}
	return problems
}

// read logs in to every node at once, reads the cluster from its control plane and each node's own state from it,
// and fills in the plan. It returns an error only for a bug in a read.
func (u *Upgrades) read(ctx context.Context, c clusters.Cluster, signer ssh.Signer, known map[uuid.UUID]ssh.PublicKey, p *UpgradePlan) error {
	conns, loginProblems, bug := connectAll(ctx, u.dial, c, signer, known)
	defer closeAll(conns)
	if bug != nil {
		return bug
	}
	for i, why := range loginProblems {
		if why != "" {
			p.Problems = append(p.Problems, c.Nodes[i].Name+": "+why)
		}
	}
	// The cluster has one control plane, listed first, which the cluster is read through
	cp := conns[0]
	if cp == nil {
		return nil
	}
	k, err := readCluster(ctx, cp)
	if err != nil {
		p.Problems = append(p.Problems, fmt.Sprintf("Velrod couldn't read the cluster from %s: %s", c.Nodes[0].Name, prose.Sentence(err)))
		return nil
	}
	p.Release = k.release
	for i, n := range p.Nodes {
		if kn, ok := k.nodes[n.Name]; ok {
			p.Nodes[i].Kubelet = strings.TrimPrefix(kn.Status.NodeInfo.KubeletVersion, "v")
		}
	}
	if p.Target, err = upgradeTarget(ctx, cp, k.release); err != nil {
		p.Problems = append(p.Problems, fmt.Sprintf("Velrod couldn't tell which release comes next: %s", prose.Sentence(err)))
		return nil
	}
	p.Problems = append(p.Problems, k.problems(c)...)
	if p.Target == "" {
		return nil
	}

	// Each node's own state, read side by side, then said in the cluster's order
	nodeProblems := make([][]string, len(c.Nodes))
	var reads jobs.Group
	for i, n := range c.Nodes {
		if conns[i] == nil {
			continue
		}
		reads.Go(func() {
			etcd := int64(0)
			if i == 0 {
				etcd = k.etcd
			}
			nodeProblems[i] = nodeUpgradeProblems(ctx, conns[i], c, n, p.Target, etcd)
		})
	}
	if bug := reads.Wait(); bug != nil {
		return bug
	}
	for _, problems := range nodeProblems {
		p.Problems = append(p.Problems, problems...)
	}
	p.Warnings = upgradeWarnings(c, k, p)
	return nil
}

// clusterReading is what the control plane says of its cluster.
type clusterReading struct {
	// release is the API server's, like 1.37.3
	release string
	nodes   map[string]kubeNode
	// blocking names the PodDisruptionBudgets that let no Pod go now, as namespace/name
	blocking []string
	// etcd is the size of etcd's data on the control plane, in bytes, 0 when etcd doesn't run there as kubeadm runs it
	etcd int64
}

// readCluster reads the cluster through its control plane, as root with the admin kubeconfig.
func readCluster(ctx context.Context, cp *node) (clusterReading, error) {
	var k clusterReading
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := cp.readJSON(ctx, kubectl+" get --raw /version", &version); err != nil {
		return k, err
	}
	k.release = strings.TrimPrefix(version.GitVersion, "v")

	var list struct {
		Items []kubeNode `json:"items"`
	}
	if err := cp.readJSON(ctx, kubectl+" get nodes -o json", &list); err != nil {
		return k, err
	}
	k.nodes = map[string]kubeNode{}
	for _, n := range list.Items {
		k.nodes[n.Metadata.Name] = n
	}

	var budgets struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
			} `json:"metadata"`
			Status struct {
				DisruptionsAllowed int `json:"disruptionsAllowed"`
				ExpectedPods       int `json:"expectedPods"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := cp.readJSON(ctx, kubectl+" get poddisruptionbudgets -A -o json", &budgets); err != nil {
		return k, err
	}
	for _, b := range budgets.Items {
		if b.Status.DisruptionsAllowed == 0 && b.Status.ExpectedPods > 0 {
			k.blocking = append(k.blocking, b.Metadata.Namespace+"/"+b.Metadata.Name)
		}
	}

	// kubeadm's static Pod for etcd, whose data its backups copy
	out, local, err := cp.read(ctx, "test -f /etc/kubernetes/manifests/etcd.yaml && du -sb /var/lib/etcd")
	if err != nil {
		return k, err
	}
	if local {
		fields := strings.Fields(out)
		if len(fields) == 0 {
			return k, fmt.Errorf("du didn't say how big /var/lib/etcd is: %q", out)
		}
		if k.etcd, err = strconv.ParseInt(fields[0], 10, 64); err != nil {
			return k, fmt.Errorf("du didn't say how big /var/lib/etcd is: %q", out)
		}
	}
	return k, nil
}

// readJSON runs cmd on the node, as root, and reads what it printed as JSON into v. It returns what cmd said when it
// fails.
func (n *node) readJSON(ctx context.Context, cmd string, v any) error {
	out, ok, err := n.read(ctx, cmd+" 2>&1")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s failed: %s", strings.Fields(cmd)[0], remote.LastLine(out))
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("couldn't read what %s printed as JSON: %w", strings.Fields(cmd)[0], err)
	}
	return nil
}

// problems says what in the cluster keeps it from an upgrade: a node the API server has no Node for, or that isn't
// Ready, as kubeadm upgrades a cluster only while every node is, and etcd it can't take a snapshot of.
func (k clusterReading) problems(c clusters.Cluster) []string {
	var problems []string
	if k.etcd == 0 {
		problems = append(problems, fmt.Sprintf("etcd doesn't run on %s as kubeadm runs it, so Velrod can't take the snapshot of the cluster "+
			"that rolling an upgrade back restores.", c.Nodes[0].Name))
	}
	var missing, notReady []string
	for _, n := range c.Nodes {
		switch kn, ok := k.nodes[n.Name]; {
		case !ok:
			missing = append(missing, n.Name)
		case !kn.ready():
			notReady = append(notReady, n.Name)
		}
	}
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("The API server has no Node for %s, so %s out of the cluster.", prose.JoinAnd(missing),
			prose.Agree(len(missing), "it's", "they're")))
	}
	if len(notReady) > 0 {
		problems = append(problems, fmt.Sprintf("%s %s Ready, and kubeadm upgrades a cluster only while every node is.", prose.JoinAnd(notReady),
			prose.Agree(len(notReady), "isn't", "aren't")))
	}
	return problems
}

// upgradeTarget is the release a cluster at release goes to next, as the version skew policy recommends: its minor
// version's newest patch release, then once it runs that, the next minor version's newest, if Velrod manages that
// minor version. It's empty when the cluster is up to date.
func upgradeTarget(ctx context.Context, cp *node, release string) (string, error) {
	minor := minorOf(release)
	newest, err := cp.newestInRepo(ctx, minor)
	if err != nil {
		return "", err
	}
	if newest == "" {
		return "", fmt.Errorf("Kubernetes' %s apt repository lists no kubeadm release", minor)
	}
	if semver.Compare("v"+newest, "v"+release) > 0 {
		return newest, nil
	}
	next := nextMinor(minor)
	if !slices.Contains(clusters.KubernetesVersions, next) {
		return "", nil
	}
	// A repository that isn't there means the minor version isn't out yet
	newest, _ = cp.newestInRepo(ctx, next)
	return newest, nil
}

// newestInRepo is the newest kubeadm release Kubernetes' apt repository has for a minor version, read from its index
// on the node, without changing its apt sources. It returns an error when the node couldn't read the index, as when
// the repository doesn't exist.
func (n *node) newestInRepo(ctx context.Context, minor string) (string, error) {
	out, ok, err := n.read(ctx, "set -o pipefail; "+curl+" "+remote.Quote(kubernetesRepo(minor)+"Packages")+
		` | awk '/^Package: kubeadm$/ {k = 1} k && /^Version:/ {print $2; k = 0}'`)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("couldn't read the index of Kubernetes' %s apt repository", minor)
	}
	newest := ""
	for version := range strings.FieldsSeq(out) {
		release, _, _ := strings.Cut(version, "-")
		if semver.IsValid("v"+release) && (newest == "" || semver.Compare("v"+release, "v"+newest) > 0) {
			newest = release
		}
	}
	return newest, nil
}

// nextMinor is the minor version after one, like 1.38 after 1.37.
func nextMinor(minor string) string {
	major, m, _ := strings.Cut(minor, ".")
	n, err := strconv.Atoi(m)
	if err != nil {
		return ""
	}
	return major + "." + strconv.Itoa(n+1)
}

// nodeUpgradeProblems reads what an upgrade to target needs of the node, and says what it lacks: kubeadm, the kubelet and kubectl
// as apt packages from Kubernetes' repository, kubeadm no more than a minor version behind, CRI-O from its project's
// repository for a minor upgrade of a cluster that runs it, swap off, and room for the upgrade. etcd is the size of the
// control plane's etcd data, which its backups copy, 0 for a worker.
func nodeUpgradeProblems(ctx context.Context, n *node, c clusters.Cluster, nd nodes.Node, target string, etcd int64) []string {
	var problems []string
	failed := func(err error) []string {
		return append(problems, fmt.Sprintf("Velrod couldn't read %s: %s", nd.Name, prose.Sentence(err)))
	}
	installed, err := n.aptPackages(ctx, slices.Concat(kubernetesPackages, []string{"cri-o"})...)
	if err != nil {
		return failed(err)
	}
	var missing []string
	for _, name := range kubernetesPackages {
		if installed[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("On %s, %s %s installed with apt, which Velrod upgrades %s with.", nd.Name, prose.JoinAnd(missing),
			prose.Agree(len(missing), "isn't", "aren't"), prose.Agree(len(missing), "it", "them")))
	}
	if sources, err := kubernetesSource.files(ctx, n); err != nil {
		return failed(err)
	} else if len(sources) == 0 {
		problems = append(problems, fmt.Sprintf("%s doesn't get Kubernetes from pkgs.k8s.io, the Kubernetes project's apt repository, "+
			"which Velrod upgrades it from.", nd.Name))
	}
	// kubeadm upgrades a node from the minor version before the one it goes to at most (kubeadm's version skew policy)
	if kubeadm, _, _ := strings.Cut(installed["kubeadm"], "-"); kubeadm != "" && minorOf(kubeadm) != minorOf(target) &&
		nextMinor(minorOf(kubeadm)) != minorOf(target) {
		problems = append(problems, fmt.Sprintf("%s has kubeadm %s, and kubeadm upgrades a node only from the minor version before %s.",
			nd.Name, kubeadm, minorOf(target)))
	}
	// CRI-O's minor versions follow Kubernetes', so one of another minor version moves with it
	if c.ContainerRuntime == clusters.RuntimeCRIO && minorOf(installed["cri-o"]) != minorOf(target) {
		sources, err := crioSource.files(ctx, n)
		if err != nil {
			return failed(err)
		}
		if len(sources) == 0 || installed["cri-o"] == "" {
			problems = append(problems, fmt.Sprintf("%s doesn't get CRI-O from its project's apt repository, which Velrod moves to CRI-O %s with Kubernetes.",
				nd.Name, minorOf(target)))
		}
	}
	if out, _, err := n.read(ctx, "swapon --noheadings --show=NAME"); err != nil {
		return failed(err)
	} else if strings.TrimSpace(out) != "" {
		problems = append(problems, fmt.Sprintf("%s has swap on, which kubeadm needs off. Turn it off with swapoff -a, and take it out of "+
			"/etc/fstab so it stays off.", nd.Name))
	}
	out, _, err := n.read(ctx, "df -B1 --output=avail /var/lib | tail -n 1")
	if err != nil {
		return failed(err)
	}
	free, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return failed(fmt.Errorf("df didn't say how much space /var/lib has free: %q", out))
	}
	if need := upgradeRoom + 2*etcd; free < need {
		why := "for the new images and packages"
		if etcd > 0 {
			why += ", and two copies of etcd's data: Velrod's snapshot and kubeadm's backup"
		}
		problems = append(problems, fmt.Sprintf("%s has %s free in /var/lib, and the upgrade needs %s there, %s.", nd.Name, gib(free), gib(need), why))
	}
	return problems
}

// aptPackages reads the versions of those of names dpkg has installed, like kubeadm 1.37.3-1.1, by name.
func (n *node) aptPackages(ctx context.Context, names ...string) (map[string]string, error) {
	out, _, err := n.read(ctx, listPackages(names))
	if err != nil {
		return nil, err
	}
	installed := map[string]string{}
	for _, p := range parsePackages(out) {
		installed[p.name] = p.version
	}
	return installed, nil
}

// listPackages lists those of names dpkg knows, each as its name, version and status, like kubeadm 1.37.3-1.1 hi.
// Names it doesn't know make it exit 1, after it lists the others.
func listPackages(names []string) string {
	return `dpkg-query -W -f='${Package} ${Version} ${db:Status-Abbrev}\n' ` + quoteAll(names) + " 2>/dev/null"
}

// installedPackage is a package dpkg has installed, as listPackages lists it.
type installedPackage struct {
	name, version string
	held          bool
}

// parsePackages reads what listPackages printed, leaving out the packages dpkg knows but hasn't installed.
func parsePackages(out string) []installedPackage {
	var list []installedPackage
	for line := range strings.SplitSeq(out, "\n") {
		// The status's second letter is i once it's installed, and its first h once it's held, as in "hi"
		if f := strings.Fields(line); len(f) == 3 && len(f[2]) >= 2 && f[2][1] == 'i' {
			list = append(list, installedPackage{name: f[0], version: f[1], held: f[2][0] == 'h'})
		}
	}
	return list
}

// upgradeWarnings says what an upgrade to the plan's target does to the cluster's workloads, in each mode.
func upgradeWarnings(c clusters.Cluster, k clusterReading, p *UpgradePlan) []UpgradeWarning {
	warnings := []UpgradeWarning{
		{Message: fmt.Sprintf("The API server restarts as %s is upgraded, so kubectl and anything else that calls it stop answering for a minute or two.",
			c.Nodes[0].Name)},
		{Mode: UpgradeAllAtOnce, Message: "Every worker is drained at once, so the cluster's workloads stop until the upgrade is done."},
	}
	var takers []string
	for _, n := range c.Nodes {
		if kn, ok := k.nodes[n.Name]; ok && kn.takesWorkloads() {
			takers = append(takers, n.Name)
		}
	}
	if len(takers) == 1 {
		warnings = append(warnings, UpgradeWarning{Mode: UpgradeOneAtATime, Message: fmt.Sprintf("Only %s runs workloads, so draining it "+
			"stops them until it's upgraded and back. Add a worker first to keep them running.", takers[0])})
	}
	if len(k.blocking) > 0 {
		warnings = append(warnings, UpgradeWarning{Mode: UpgradeOneAtATime, Message: fmt.Sprintf("%s %s no Pod to go right now, so "+
			"draining a node one of %s Pods runs on waits, and gives up if none can go.",
			prose.Agree(len(k.blocking), "The PodDisruptionBudget ", "The PodDisruptionBudgets ")+prose.JoinAnd(k.blocking),
			prose.Agree(len(k.blocking), "allows", "allow"), prose.Agree(len(k.blocking), "its", "their"))})
	}
	if minorOf(p.Target) != minorOf(p.Release) {
		warnings = append(warnings, UpgradeWarning{Message: fmt.Sprintf("Velrod leaves %s as it is. Check that it supports Kubernetes %s first.",
			c.CNI.Name(), minorOf(p.Target))})
	}
	return warnings
}

// gib says a size in GiB, to a tenth.
func gib(bytes int64) string {
	return strconv.FormatFloat(float64(bytes)/(1<<30), 'f', 1, 64) + " GiB"
}
