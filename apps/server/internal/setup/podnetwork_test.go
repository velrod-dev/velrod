package setup

import (
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// quickNetwork has the Pod network's readiness asked after every millisecond, for at most timeout.
func quickNetwork(t *testing.T, timeout time.Duration) {
	t.Helper()
	quickPolls(t, time.Minute)
	before := networkTimeout
	networkTimeout = timeout
	t.Cleanup(func() { networkTimeout = before })
}

func installPodNetworkOn(t *testing.T, m *fakeNode, c clusters.Cluster) ([]Change, error, []string) {
	t.Helper()
	var log []string
	n := &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}
	changes, err := installPodNetwork(t.Context(), n, c, testControlPlane, uuid.MustParse("01a24117-0000-7000-8000-000000000000"))
	return changes, err, log
}

// withControlPlane sets the node up to where the Pod network goes on, and returns what that changed.
func withControlPlane(t *testing.T, m *fakeNode) []Change {
	t.Helper()
	packages := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	controlPlane, err, _ := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
	if err != nil {
		t.Fatal(err)
	}
	return slices.Concat(packages, controlPlane)
}

func TestInstallFlannel(t *testing.T) {
	quickNetwork(t, time.Minute)
	m := newFakeNode()
	withControlPlane(t, m)
	// A Pod network other than Flannel's own, which its manifest gets instead
	c := testCluster
	c.CNI, c.PodNetworkCIDR = clusters.CNIFlannel, netip.MustParsePrefix("10.32.0.0/16")
	m.networkNotReady = 2
	changes, err, log := installPodNetworkOn(t, m, c)
	if err != nil {
		t.Fatalf("installPodNetwork: %v\n%s", err, strings.Join(log, "\n"))
	}
	manifest := strings.Replace(fakeFlannelManifest, `"Network": "10.244.0.0/16"`, `"Network": "10.32.0.0/16"`, 1)
	if want := []Change{{Kind: ChangePodNetwork, Name: "Flannel", Value: "0.28.11", Manifest: manifest}}; !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v\nwant %+v", changes, want)
	}
	if m.applied != manifest {
		t.Errorf("applied:\n%s", m.applied)
	}
	for _, line := range []string{`info Installing Flannel 0.28.11, its latest release, from its manifest, with the cluster's Pod network: "Network": "10.32.0.0/16".`,
		"info cp-1 is Ready, and so is CoreDNS, on the Pod network."} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}
	if m.networkNotReady != 0 {
		t.Errorf("it stopped waiting with the node not ready %d more times", m.networkNotReady)
	}
}

func TestInstallFlannelFailures(t *testing.T) {
	c := testCluster
	c.CNI = clusters.CNIFlannel
	t.Run("a manifest without the Pod network where it's expected", func(t *testing.T) {
		quickNetwork(t, time.Minute)
		m := newFakeNode()
		withControlPlane(t, m)
		m.urls["https://github.com/flannel-io/flannel/releases/download/v0.28.11/kube-flannel.yml"] = "kind: ConfigMap\n"
		changes, err, _ := installPodNetworkOn(t, m, c)
		if err == nil || err.Error() != "couldn't find the Pod network in Flannel 0.28.11's manifest, https://github.com/flannel-io/flannel/releases/download/v0.28.11/kube-flannel.yml" ||
			len(changes) != 0 || m.applied != "" {
			t.Errorf("changes = %+v, err = %v", changes, err)
		}
	})
	t.Run("the node doesn't turn ready", func(t *testing.T) {
		quickNetwork(t, 20*time.Millisecond)
		m := newFakeNode()
		withControlPlane(t, m)
		m.networkNotReady = -1
		changes, err, _ := installPodNetworkOn(t, m, c)
		// What it applied is deleted with it
		if err == nil || err.Error() != "the Pod network wasn't ready in time: cp-1 isn't Ready; kubectl -n kube-flannel logs ds/kube-flannel-ds on the node says why" ||
			len(changes) != 1 || changes[0].Kind != ChangePodNetwork {
			t.Errorf("changes = %+v, err = %v", changes, err)
		}
	})
}

func TestRollBackThePodNetwork(t *testing.T) {
	quickNetwork(t, time.Minute)
	c := testCluster
	c.CNI = clusters.CNIFlannel
	m := newFakeNode()
	before := snap(m)
	setUp := withControlPlane(t, m)
	podNetwork, err, _ := installPodNetworkOn(t, m, c)
	if err != nil {
		t.Fatal(err)
	}
	// Newest first: Flannel goes from the cluster, then the control plane's reset takes what it left on the node
	log, err := rollBackOn(t, m, setUp, podNetwork)
	if err != nil {
		t.Fatalf("rollback: %v\n%s", err, strings.Join(log, "\n"))
	}
	if got := snap(m); !reflect.DeepEqual(got, before) {
		t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", got, before)
	}
	reset := slices.IndexFunc(log, func(l string) bool { return strings.Contains(l, "# kubeadm reset") })
	links := slices.IndexFunc(log, func(l string) bool { return strings.Contains(l, "ip link delete") })
	if reset < 0 || links < reset || !slices.Contains(log, "info # "+kubectl+" delete --ignore-not-found --wait --timeout 2m -f -") {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
}

func TestRollBackThePodNetworkWithoutTheAPIServer(t *testing.T) {
	quickNetwork(t, time.Minute)
	c := testCluster
	c.CNI = clusters.CNIFlannel
	m := newFakeNode()
	withControlPlane(t, m)
	podNetwork, err, _ := installPodNetworkOn(t, m, c)
	if err != nil {
		t.Fatal(err)
	}
	// The kubelet that runs the API server stopped
	m.active["kubelet"] = false
	log, err := rollBackOn(t, m, podNetwork)
	if err != nil || !slices.Contains(log, "info The API server doesn't answer, so Flannel goes with the cluster's data when the control plane is reset.") {
		t.Errorf("err = %v\n%s", err, strings.Join(log, "\n"))
	}
}

func TestNodeStages(t *testing.T) {
	if got := nodeStages(nodes.RoleControlPlane, clusters.CNIFlannel); !slices.Equal(got, []string{StagePackages, StageControlPlane, StagePodNetwork}) {
		t.Errorf("a Flannel cluster's control plane: %v", got)
	}
	// Cilium comes next, so its cluster stops before the Pod network
	if got := nodeStages(nodes.RoleControlPlane, clusters.CNICilium); !slices.Equal(got, []string{StagePackages, StageControlPlane}) {
		t.Errorf("a Cilium cluster's control plane: %v", got)
	}
	if got := nodeStages(nodes.RoleWorker, clusters.CNIFlannel); !slices.Equal(got, []string{StagePackages}) {
		t.Errorf("a worker: %v", got)
	}
	if !slices.Contains(stages[nodes.RoleControlPlane], StagePodNetwork) {
		t.Error("removing the Pod network from a Cilium cluster's stages changed every cluster's")
	}
}
