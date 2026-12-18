package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// planServer answers a plan's reads, as root, from what it's given; anything else, or a change, fails.
type planServer struct {
	mu    sync.Mutex
	reads map[string]string
	// failing reads exit 1, printing what's given
	failing map[string]string
	ran     []string
}

func (f *planServer) Run(_ context.Context, cmd string, _ io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	inner, ok := strings.CutPrefix(cmd, "bash -c ")
	if !ok {
		return remote.Output{}, fmt.Errorf("not run as root: %s", cmd)
	}
	inner = unquote(inner)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, inner)
	if out, ok := f.failing[inner]; ok {
		return remote.Output{Stdout: []byte(out), ExitCode: 1}, nil
	}
	if out, ok := f.reads[inner]; ok {
		return remote.Output{Stdout: []byte(out)}, nil
	}
	return remote.Output{Stdout: []byte("unexpected: " + inner), ExitCode: 127}, nil
}

func (f *planServer) Close() error { return nil }

const (
	readSources = `grep -rlsE 'pkgs\.k8s\.io/core:/stable:/v[0-9]+\.[0-9]+/' --include='*.list' --include='*.sources' /etc/apt/sources.list /etc/apt/sources.list.d`
	readCRIO    = `grep -rlsE 'isv:/cri-o:/stable:/v[0-9]+\.[0-9]+/' --include='*.list' --include='*.sources' /etc/apt/sources.list /etc/apt/sources.list.d`
	readSwap    = "swapon --noheadings --show=NAME"
	readFree    = "df -B1 --output=avail /var/lib | tail -n 1"
	readEtcd    = "test -f /etc/kubernetes/manifests/etcd.yaml && du -sb /var/lib/etcd"
)

func readIndex(minor string) string {
	return "set -o pipefail; " + curl + " " + remote.Quote(kubernetesRepo(minor)+"Packages") +
		` | awk '/^Package: kubeadm$/ {k = 1} k && /^Version:/ {print $2; k = 0}'`
}

func readPackages() string {
	return `dpkg-query -W -f='${Package} ${Version} ${db:Status-Abbrev}\n' 'kubelet' 'kubeadm' 'kubectl' 'cri-o' 2>/dev/null`
}

// labNode is a Node as the lab's API server lists it: Ready, at release, the control plane with kubeadm's taint
func labNode(name, release string, controlPlane bool) map[string]any {
	n := map[string]any{
		"metadata": map[string]any{"name": name},
		"spec":     map[string]any{},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "MemoryPressure", "status": "False"}, map[string]any{"type": "Ready", "status": "True"}},
			"nodeInfo":   map[string]any{"kubeletVersion": "v" + release, "machineID": name + "-machine"},
		},
	}
	if controlPlane {
		n["spec"] = map[string]any{"taints": []any{map[string]any{"key": "node-role.kubernetes.io/control-plane", "effect": "NoSchedule"}}}
	}
	return n
}

// lab is the lab's cluster, cp-1 and worker-1, at release, with what each of its servers answers
type lab struct {
	cluster clusters.Cluster
	servers map[string]*planServer
	kube    []map[string]any
	budgets []any
}

func newLab(t *testing.T, release string, workers ...string) *lab {
	t.Helper()
	l := &lab{cluster: clusters.Cluster{ID: uuid.New(), Name: "Lab", KubernetesVersion: minorOf(release), ContainerRuntime: clusters.RuntimeContainerd,
		CNI: clusters.CNIFlannel, SetUp: true}, servers: map[string]*planServer{}}
	packages := fmt.Sprintf("kubeadm %[1]s-1.1 hi \nkubectl %[1]s-1.1 hi \nkubelet %[1]s-1.1 hi \n", release)
	for i, name := range append([]string{"cp-1"}, workers...) {
		role := nodes.RoleWorker
		if i == 0 {
			role = nodes.RoleControlPlane
		}
		l.cluster.Nodes = append(l.cluster.Nodes, nodes.Node{ID: uuid.New(), Name: name, Role: role, Address: name + ".lab", SSHPort: 22, SSHUser: "root",
			Status: nodes.StatusSetUp})
		l.kube = append(l.kube, labNode(name, release, i == 0))
		l.servers[name+".lab"] = &planServer{reads: map[string]string{
			readPackages(): packages, readSources: "/etc/apt/sources.list.d/kubernetes.list\n", readSwap: "", readFree: "17607434240\n",
		}, failing: map[string]string{}}
	}
	cp := l.servers["cp-1.lab"]
	cp.reads[kubectl+" get --raw /version 2>&1"] = `{"major":"1","minor":"37","gitVersion":"v` + release + `"}`
	cp.reads[readEtcd] = "144801792\t/var/lib/etcd\n"
	// The lab's 1.37 repository on 2026-12-11, its releases listed once for each architecture; 1.38 isn't out
	cp.reads[readIndex("1.37")] = strings.Repeat("1.37.2-1.1\n1.37.3-1.1\n1.37.4-1.1\n", 3)
	cp.reads[readIndex("1.36")] = "1.36.7-1.1\n1.36.8-1.1\n"
	cp.failing[readIndex("1.38")] = ""
	return l
}

func (l *lab) plan(t *testing.T) (UpgradePlan, error) {
	t.Helper()
	if cp, ok := l.servers["cp-1.lab"]; ok {
		list, _ := json.Marshal(map[string]any{"items": l.kube})
		cp.reads[kubectl+" get nodes -o json 2>&1"] = string(list)
		budgets, _ := json.Marshal(map[string]any{"items": l.budgets})
		cp.reads[kubectl+" get poddisruptionbudgets -A -o json 2>&1"] = string(budgets)
	}

	u := &Upgrades{dial: func(_ context.Context, target remote.Target, _ ssh.Signer, _ ssh.PublicKey) (session, error) {
		s, ok := l.servers[target.Address]
		if !ok {
			return nil, errors.New("connection refused")
		}
		return s, nil
	}}
	known := map[uuid.UUID]ssh.PublicKey{}
	p := UpgradePlan{}
	for _, n := range l.cluster.Nodes {
		known[n.ID] = newSigner(t).PublicKey()
		p.Nodes = append(p.Nodes, UpgradeNode{ID: n.ID, Name: n.Name, Role: n.Role})
	}
	err := u.read(t.Context(), l.cluster, nil, known, &p)
	return p, err
}

func warningsIn(p UpgradePlan, mode UpgradeMode) []string {
	var out []string
	for _, w := range p.Warnings {
		if w.Mode == mode {
			out = append(out, w.Message)
		}
	}
	return out
}

func TestPlanAPatchUpgrade(t *testing.T) {
	l := newLab(t, "1.37.3", "worker-1")
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	// The minor version's newest patch release first, as the version skew policy recommends
	if p.Release != "1.37.3" || p.Target != "1.37.4" || len(p.Problems) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	if p.Nodes[0].Kubelet != "1.37.3" || p.Nodes[1].Kubelet != "1.37.3" {
		t.Errorf("nodes = %+v", p.Nodes)
	}
	if got := warningsIn(p, ""); len(got) != 1 || !strings.HasPrefix(got[0], "The API server restarts as cp-1 is upgraded") {
		t.Errorf("warnings for both = %q", got)
	}
	if got := warningsIn(p, UpgradeAllAtOnce); len(got) != 1 || !strings.Contains(got[0], "workloads stop until the upgrade is done") {
		t.Errorf("warnings for all at once = %q", got)
	}
	// The tainted control plane and one worker: draining the worker leaves the workloads nowhere to go
	if got := warningsIn(p, UpgradeOneAtATime); !slices.Equal(got, []string{
		"Only worker-1 runs workloads, so draining it stops them until it's upgraded and back. Add a worker first to keep them running."}) {
		t.Errorf("warnings for one at a time = %q", got)
	}
	// It reads, and changes nothing
	for _, s := range l.servers {
		if slices.ContainsFunc(s.ran, func(c string) bool { return strings.HasPrefix(c, "exec 2>&1") }) {
			t.Errorf("changed something: %q", s.ran)
		}
	}
}

func TestPlanAMinorUpgrade(t *testing.T) {
	l := newLab(t, "1.36.8", "worker-1", "worker-2")
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	// On the newest patch release already, so the next minor version's newest
	if p.Target != "1.37.4" || len(p.Problems) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	// Two workers take the workloads in turn; the Pod network stays as it is
	if got := warningsIn(p, UpgradeOneAtATime); len(got) != 0 {
		t.Errorf("warnings for one at a time = %q", got)
	}
	if got := warningsIn(p, ""); len(got) != 2 || got[1] != "Velrod leaves Flannel as it is. Check that it supports Kubernetes 1.37 first." {
		t.Errorf("warnings for both = %q", got)
	}
}

func TestPlanUpToDate(t *testing.T) {
	l := newLab(t, "1.37.4", "worker-1")
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	// 1.38 isn't one Velrod manages yet, so there's nothing to go to, and nothing of the nodes' own to read
	if p.Release != "1.37.4" || p.Target != "" || len(p.Problems) != 0 || len(p.Warnings) != 0 {
		t.Errorf("plan = %+v", p)
	}
	if slices.Contains(l.servers["worker-1.lab"].ran, readSwap) {
		t.Errorf("read worker-1: %q", l.servers["worker-1.lab"].ran)
	}
}

func TestPlanProblems(t *testing.T) {
	l := newLab(t, "1.37.3", "worker-1", "worker-2", "worker-3")
	// worker-1's kubelet is down, cp-1 has too little room, worker-2 has swap on and no Kubernetes from pkgs.k8s.io
	l.kube[1]["status"].(map[string]any)["conditions"] = []any{map[string]any{"type": "Ready", "status": "Unknown"}}
	l.servers["cp-1.lab"].reads[readFree] = "1000000000\n"
	l.servers["worker-2.lab"].reads[readSwap] = "/swap.img\n"
	l.servers["worker-2.lab"].failing[readSources] = ""
	// worker-3 runs kubeadm two minor versions behind, and its kubectl isn't an apt package
	l.servers["worker-3.lab"].reads[readPackages()] = "kubeadm 1.35.9-1.1 hi \nkubectl 1.35.9-1.1 un \nkubelet 1.35.9-1.1 hi \n"
	l.budgets = []any{map[string]any{"metadata": map[string]any{"namespace": "default", "name": "web"},
		"status": map[string]any{"disruptionsAllowed": 0, "expectedPods": 2}}}
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"worker-1 isn't Ready, and kubeadm upgrades a cluster only while every node is.",
		"cp-1 has 0.9 GiB free in /var/lib, and the upgrade needs 1.3 GiB there, for the new images and packages, and two copies of etcd's data: " +
			"Velrod's snapshot and kubeadm's backup.",
		"worker-2 doesn't get Kubernetes from pkgs.k8s.io, the Kubernetes project's apt repository, which Velrod upgrades it from.",
		"worker-2 has swap on, which kubeadm needs off. Turn it off with swapoff -a, and take it out of /etc/fstab so it stays off.",
		"On worker-3, kubectl isn't installed with apt, which Velrod upgrades it with.",
		"worker-3 has kubeadm 1.35.9, and kubeadm upgrades a node only from the minor version before 1.37.",
	}
	if !slices.Equal(p.Problems, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(p.Problems, "\n"), strings.Join(want, "\n"))
	}
	if got := warningsIn(p, UpgradeOneAtATime); len(got) != 1 || got[0] != "The PodDisruptionBudget default/web allows no Pod to go right now, "+
		"so draining a node one of its Pods runs on waits, and gives up if none can go." {
		t.Errorf("warnings for one at a time = %q", got)
	}
}

func TestPlanWithoutALogin(t *testing.T) {
	// A worker that refuses Velrod, and a control plane whose etcd isn't kubeadm's
	l := newLab(t, "1.37.3", "worker-1", "worker-2")
	delete(l.servers, "worker-2.lab")
	l.servers["cp-1.lab"].failing[readEtcd] = ""
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Problems) != 2 || !strings.HasPrefix(p.Problems[0], "worker-2: ") ||
		!strings.HasPrefix(p.Problems[1], "etcd doesn't run on cp-1 as kubeadm runs it") {
		t.Errorf("problems = %q", p.Problems)
	}

	// Without the control plane, there's no cluster to read
	l = newLab(t, "1.37.3", "worker-1")
	delete(l.servers, "cp-1.lab")
	if p, err = l.plan(t); err != nil || len(p.Problems) != 1 || !strings.HasPrefix(p.Problems[0], "cp-1: ") || p.Target != "" {
		t.Errorf("plan = %+v, %v", p, err)
	}
}

func TestPlanCRIO(t *testing.T) {
	// A minor upgrade moves CRI-O to the same minor version, from its project's repository
	l := newLab(t, "1.36.8", "worker-1")
	l.cluster.ContainerRuntime = clusters.RuntimeCRIO
	for _, s := range l.servers {
		s.reads[readPackages()] += "cri-o 1.36.2-1.1 ii \n"
		s.reads[readCRIO] = "/etc/apt/sources.list.d/cri-o.list\n"
	}
	l.servers["worker-1.lab"].failing[readCRIO] = ""
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Problems, []string{"worker-1 doesn't get CRI-O from its project's apt repository, which Velrod moves to CRI-O 1.37 with Kubernetes."}) {
		t.Errorf("problems = %q", p.Problems)
	}
}

func TestRecordProblems(t *testing.T) {
	c := clusters.Cluster{SetUp: true, Nodes: []nodes.Node{
		{Name: "cp-1", Status: nodes.StatusSetUp}, {Name: "w1", Status: nodes.StatusSetUp},
		{Name: "w2", Status: nodes.StatusSettingUp}, {Name: "w3", Status: nodes.StatusChecked}, {Name: "w4", Status: nodes.StatusSettingUp},
		{Name: "w5", Status: nodes.StatusSetUp, Removing: true},
	}}
	want := []string{
		"w2 and w4 are being set up, and Velrod upgrades a cluster once every node is set up.",
		"w3 is checked but not set up, and Velrod upgrades a cluster once every node is set up.",
		"w5 is being removed, and Velrod upgrades a cluster once every node is set up.",
	}
	if got := recordProblems(c); !slices.Equal(got, want) {
		t.Errorf("problems = %q", got)
	}
	if got := recordProblems(clusters.Cluster{}); len(got) != 1 || got[0] != "The cluster isn't set up yet, so there's nothing to upgrade." {
		t.Errorf("not set up: %q", got)
	}
}

// The lab's kubeadm upgrade plan, kept from its control plane, names the release this one picks
func TestLabPlanAgreesWithKubeadm(t *testing.T) {
	data, err := os.ReadFile("testdata/upgrade-plan.json")
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		AvailableUpgrades []struct {
			Components []struct {
				Name, CurrentVersion, NewVersion string
			} `json:"components"`
		} `json:"availableUpgrades"`
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	l := newLab(t, "1.37.3", "worker-1")
	p, err := l.plan(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range plan.AvailableUpgrades[0].Components {
		if c.Name == "kube-apiserver" && (c.CurrentVersion != "v"+p.Release || c.NewVersion != "v"+p.Target) {
			t.Errorf("kubeadm goes from %s to %s; the plan from %s to %s", c.CurrentVersion, c.NewVersion, p.Release, p.Target)
		}
	}
}

func TestMoveRepo(t *testing.T) {
	m := newFakeNode()
	// Velrod's own source, one in deb822 form as a connected node may have it, and Debian's, which stays
	m.files[kubernetesSources] = "deb [signed-by=" + kubernetesKey + "] https://pkgs.k8s.io/core:/stable:/v1.36/deb/ /\n"
	m.files["/etc/apt/sources.list.d/k8s.sources"] = "Types: deb\nURIs: https://pkgs.k8s.io/core:/stable:/v1.36/deb/\nSuites: /\n"
	s := &stageChanges{node: &node{s: m, sudo: true, log: func(runlog.Level, string) {}}, suffix: ".velrod-01a24117"}
	if err := s.moveRepo(t.Context(), kubernetesSource, "1.37"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.files[kubernetesSources], "/v1.37/deb/") || !strings.Contains(m.files["/etc/apt/sources.list.d/k8s.sources"], "URIs: https://pkgs.k8s.io/core:/stable:/v1.37/deb/") {
		t.Errorf("files = %v", m.files)
	}
	if m.files["/etc/apt/sources.list.d/debian.sources"] != "URIs: http://deb.debian.org/debian\n" {
		t.Errorf("Debian's sources changed: %q", m.files["/etc/apt/sources.list.d/debian.sources"])
	}
	// Each kept as it was, for undoing
	if len(s.changes) != 2 || s.changes[0].Backup == "" || !strings.Contains(m.files[s.changes[0].Backup], "/v1.36/") {
		t.Errorf("changes = %+v", s.changes)
	}
	// Again, nothing's left to move
	s.changes = nil
	if err := s.moveRepo(t.Context(), kubernetesSource, "1.37"); err != nil || len(s.changes) != 0 {
		t.Errorf("again: %+v, %v", s.changes, err)
	}
}
