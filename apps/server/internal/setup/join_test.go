package setup

import (
	"context"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

var testWorker = nodes.Node{Role: nodes.RoleWorker, Name: "worker-1", Address: "w1.example.com", SSHPort: 22, SSHUser: "ops"}

// readyControlPlane is a control plane whose stages are done, on m.
func readyControlPlane(t *testing.T, m *fakeNode) *controlPlane {
	t.Helper()
	withControlPlane(t, m)
	// Its Pod network is up, so CoreDNS is ready
	m.applied = "the Pod network"
	cp := newControlPlane(testControlPlane, func(context.Context) (*node, error) {
		return &node{s: m, sudo: true, log: func(runlog.Level, string) {}}, nil
	})
	cp.done(true)
	return cp
}

func joinOn(t *testing.T, m *fakeNode, cp *controlPlane) ([]Change, error, []string) {
	t.Helper()
	return joinClusterOn(t, m, cp, testCluster)
}

func joinClusterOn(t *testing.T, m *fakeNode, cp *controlPlane, c clusters.Cluster) ([]Change, error, []string) {
	t.Helper()
	var log []string
	conn := &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}
	changes, err := joinCluster(t.Context(), stageRun{conn: conn, cluster: c, node: testWorker, runID: uuid.MustParse("01a24117-0000-7000-8000-000000000000"), controlPlane: cp})
	return changes, err, log
}

func TestParseJoinCommand(t *testing.T) {
	if got, ok := parseJoinCommand(fakeJoinCommand); !ok || got != (joinCommand{"10.0.0.1:6443", "abcdef.0123456789abcdef", "sha256:1a2b3c"}) {
		t.Errorf("parseJoinCommand = %+v, %v", got, ok)
	}
	// Without the CA's hash, a node couldn't be sure of the control plane it joins
	if _, ok := parseJoinCommand("kubeadm join 10.0.0.1:6443 --token abcdef.0123456789abcdef\n"); ok {
		t.Error("a join command without the CA's hash parsed")
	}
}

func TestJoinConfig(t *testing.T) {
	join := joinCommand{"10.0.0.1:6443", "abcdef.0123456789abcdef", "sha256:1a2b3c"}
	want := `apiVersion: kubeadm.k8s.io/v1beta4
kind: JoinConfiguration
discovery:
  bootstrapToken:
    apiServerEndpoint: "10.0.0.1:6443"
    token: "abcdef.0123456789abcdef"
    caCertHashes:
      - "sha256:1a2b3c"
nodeRegistration:
  name: "worker-1"
  criSocket: "unix:///var/run/containerd/containerd.sock"
`
	if got := joinConfig(testWorker, containerdSocket, join); got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}
	n := testWorker
	n.InternalIP = netip.MustParseAddr("192.168.77.2")
	want += "  kubeletExtraArgs:\n    - name: node-ip\n      value: \"192.168.77.2\"\n"
	if got := joinConfig(n, containerdSocket, join); got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}
}

func TestJoinCluster(t *testing.T) {
	quickNetwork(t, time.Minute)
	machine := newFakeNode()
	cp := readyControlPlane(t, machine)
	m := newFakeNode()
	setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	// Ready, it keeps Cilium's taint a while, which the join waits out
	m.tainted = 2
	changes, err, log := joinOn(t, m, cp)
	if err != nil {
		t.Fatalf("joinCluster: %v\n%s", err, strings.Join(log, "\n"))
	}
	if m.tainted != 0 {
		t.Errorf("it stopped waiting with the node tainted %d more times", m.tainted)
	}
	if len(changes) != 1 || changes[0].Kind != ChangeJoin || changes[0].Name != "10.0.0.1:6443" || changes[0].Value != "v1.37.3" || changes[0].Partial ||
		changes[0].Links == nil || changes[0].Settings["kernel.panic"] != "0" {
		t.Errorf("changes = %+v", changes)
	}
	if m.joinConfig != joinConfig(testWorker, containerdSocket, joinCommand{"10.0.0.1:6443", "abcdef.0123456789abcdef", "sha256:1a2b3c"}) {
		t.Errorf("kubeadm join got:\n%s", m.joinConfig)
	}
	// The token stays out of the log
	if !slices.Contains(log, `info       token: "<withheld>"`) || slices.ContainsFunc(log, func(l string) bool { return strings.Contains(l, "0123456789abcdef") }) {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
	// Once the workers have joined, the token goes, and CoreDNS spreads over them
	if !slices.Equal(machine.tokens, []string{"abcdef"}) {
		t.Errorf("tokens on the control plane: %q", machine.tokens)
	}
	cp.finish(t.Context(), 2)
	if len(machine.tokens) != 0 || !slices.Equal(dnsNodes(machine), []string{"cp-1", "worker-1"}) {
		t.Errorf("after finish: tokens %q, CoreDNS on %q", machine.tokens, machine.dns)
	}
}

// dnsNodes are the nodes CoreDNS's Pods run on, in order, once each.
func dnsNodes(m *fakeNode) []string {
	var on []string
	for _, p := range m.dns {
		_, node, _ := strings.Cut(p, "@")
		on = append(on, node)
	}
	slices.Sort(on)
	return slices.Compact(on)
}

func TestRebalanceCoreDNS(t *testing.T) {
	quickPolls(t, time.Minute)
	for _, tc := range []struct {
		name  string
		dns   []string
		to    []string
		nodes int
		moves int
		on    []string
		err   string
	}{
		{name: "all on the control plane", dns: []string{"coredns-a@cp-1", "coredns-b@cp-1"}, nodes: 2, moves: 1, on: []string{"cp-1", "worker-1"}},
		{name: "spread already", dns: []string{"coredns-a@cp-1", "coredns-b@worker-1"}, nodes: 2, on: []string{"cp-1", "worker-1"}},
		{name: "three over three", dns: []string{"coredns-a@cp-1", "coredns-b@cp-1", "coredns-c@cp-1"}, to: []string{"worker-1", "worker-2"}, nodes: 3, moves: 2,
			on: []string{"cp-1", "worker-1", "worker-2"}},
		{name: "more nodes than Pods", dns: []string{"coredns-a@cp-1", "coredns-b@cp-1"}, nodes: 3, moves: 1, on: []string{"cp-1", "worker-1"}},
		// The scheduler keeps it where it was, as when the workers can't take it
		{name: "nowhere else", dns: []string{"coredns-a@cp-1", "coredns-b@cp-1"}, to: []string{"cp-1", "cp-1"}, nodes: 2, moves: 2, on: []string{"cp-1"},
			err: "its Pods still run on just cp-1 after 2 moves"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newFakeNode()
			m.files[adminConf], m.active["kubelet"], m.applied = "kubeadm", true, "the Pod network"
			m.dns, m.dnsTo = tc.dns, tc.to
			var log []string
			n := &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}
			err := n.rebalanceCoreDNS(t.Context(), tc.nodes)
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || err.Error() != tc.err) {
				t.Errorf("err = %v", err)
			}
			moves := 0
			for _, c := range m.changed {
				if strings.Contains(c, " delete pod ") {
					moves++
				}
			}
			if moves != tc.moves || !slices.Equal(dnsNodes(m), tc.on) {
				t.Errorf("%d moves, CoreDNS on %q\n%s", moves, m.dns, strings.Join(log, "\n"))
			}
			if tc.err == "" && log[len(log)-1] != "info CoreDNS runs on "+prose.JoinAnd(tc.on)+"." {
				t.Errorf("log:\n%s", strings.Join(log, "\n"))
			}
		})
	}
}

func TestFinish(t *testing.T) {
	quickPolls(t, time.Minute)
	for _, stopping := range []bool{false, true} {
		m := newFakeNode()
		cp := readyControlPlane(t, m)
		if _, err := cp.command(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		if stopping {
			stop()
		}
		cp.finish(ctx, 2)
		stop()
		// The join token goes either way; CoreDNS waits for the next try when the worker is stopping
		deleted := slices.Contains(m.changed, "kubeadm token delete abcdef")
		moved := slices.ContainsFunc(m.changed, func(c string) bool { return strings.Contains(c, " delete pod ") })
		if !deleted || moved == stopping {
			t.Errorf("stopping %v: token deleted %v, CoreDNS moved %v", stopping, deleted, moved)
		}
	}
}

func TestJoinClusterTainted(t *testing.T) {
	quickNetwork(t, 0)
	cp := readyControlPlane(t, newFakeNode())
	m := newFakeNode()
	setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	m.tainted = -1
	_, err, _ := joinOn(t, m, cp)
	want := "the node wasn't ready for Pods in time after kubeadm join: worker-1 is Ready, but its taint node.cilium.io/agent-not-ready keeps Pods off it; " +
		"journalctl -u kubelet on it, or kubectl describe node worker-1 on the control plane, says why"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v", err)
	}
}

func TestJoinClusterAfterAnEarlierTry(t *testing.T) {
	quickNetwork(t, time.Minute)
	cp := readyControlPlane(t, newFakeNode())
	m := newFakeNode()
	setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	if _, err, _ := joinOn(t, m, cp); err != nil {
		t.Fatal(err)
	}
	// The worker stopped before it recorded the stage done, so it runs again: kubeadm's leftovers go first
	m.changed = nil
	if _, err, log := joinOn(t, m, cp); err != nil || !strings.HasPrefix(m.changed[0], "kubeadm reset --force") {
		t.Errorf("err = %v, ran %q\n%s", err, m.changed, strings.Join(log, "\n"))
	}
}

func TestControlPlaneWait(t *testing.T) {
	cp := newControlPlane(testControlPlane, nil)
	cp.done(false)
	if err := cp.wait(t.Context()); err == nil || err.Error() != "the control plane, cp-1, isn't set up, so this node can't join the cluster" {
		t.Errorf("err = %v", err)
	}
	// A worker waiting when the run stops gives up
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := newControlPlane(testControlPlane, nil).wait(ctx); err != context.Canceled {
		t.Errorf("err = %v", err)
	}
	// With no worker joining, nothing logged in to the control plane, and finishing leaves it be
	newControlPlane(testControlPlane, nil).finish(t.Context(), 1)
}

func TestRollBackTheWorker(t *testing.T) {
	quickNetwork(t, time.Minute)
	for _, runtime := range []clusters.Runtime{clusters.RuntimeContainerd, clusters.RuntimeCRIO} {
		t.Run(string(runtime), func(t *testing.T) {
			cp := readyControlPlane(t, newFakeNode())
			m := newFakeNode()
			before := snap(m)
			c := testCluster
			c.ContainerRuntime = runtime
			packages := setUpOn(t, m, runtime, "01a24117-0000-7000-8000-000000000000")
			join, err, _ := joinClusterOn(t, m, cp, c)
			if err != nil {
				t.Fatal(err)
			}
			if log, err := rollBackOn(t, m, slices.Concat(packages, join)); err != nil {
				t.Fatalf("rollback: %v\n%s", err, strings.Join(log, "\n"))
			}
			if got := snap(m); !reflect.DeepEqual(got, before) {
				t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", got, before)
			}
		})
	}
}

func TestInstallFlannelOnAnInternalNetwork(t *testing.T) {
	quickNetwork(t, time.Minute)
	m := newFakeNode()
	withControlPlane(t, m)
	// The control plane on its internal IP, which every node reaches through the interface Flannel should use
	c := testCluster
	c.CNI = clusters.CNIFlannel
	n := testControlPlane
	n.InternalIP = netip.MustParseAddr("192.168.77.1")
	c.Nodes = []nodes.Node{n, testWorker}
	if _, err, log := installPodNetworkOn(t, m, c); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(log, "\n"))
	}
	if !strings.Contains(m.applied, "        - --kube-subnet-mgr\n        - --iface-can-reach=192.168.77.1\n") {
		t.Errorf("applied:\n%s", m.applied)
	}
}

func TestIdentitySame(t *testing.T) {
	w2 := identity{"0f1e2d3c4b5a69788796a5b4c3d2e1f0", "a1b2c3d4-0000-4000-8000-000000000001"}
	for _, tt := range []struct {
		name  string
		other identity
		want  bool
	}{
		{"the same server", w2, true},
		{"as another tool writes it", identity{" 0F1E2D3C4B5A69788796A5B4C3D2E1F0\n", "A1B2C3D4-0000-4000-8000-000000000001"}, true},
		{"another machine ID", identity{"ffffffffffffffffffffffffffffffff", w2.systemUUID}, false},
		{"a clone, with the machine ID but not the system UUID", identity{w2.machineID, "a1b2c3d4-0000-4000-8000-000000000002"}, false},
		{"a server without firmware tables", identity{w2.machineID, ""}, true},
		{"no machine ID", identity{"", w2.systemUUID}, false},
	} {
		if got := w2.same(tt.other); got != tt.want {
			t.Errorf("%s: same = %v, want %v", tt.name, got, tt.want)
		}
		if got := tt.other.same(w2); got != tt.want {
			t.Errorf("%s, the other way round: same = %v, want %v", tt.name, got, tt.want)
		}
	}
}
