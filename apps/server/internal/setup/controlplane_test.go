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

var (
	testCluster = clusters.Cluster{Name: "prod", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd,
		PodNetworkCIDR: netip.MustParsePrefix("10.244.0.0/16"), ServiceCIDR: netip.MustParsePrefix("10.96.0.0/12"), DNSDomain: "cluster.local"}
	testControlPlane = nodes.Node{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "cp.example.com", SSHPort: 22, SSHUser: "root"}
)

// quickPolls has the control plane's readiness asked after every millisecond, for at most timeout.
func quickPolls(t *testing.T, timeout time.Duration) {
	t.Helper()
	before, beforeInterval := readyTimeout, pollInterval
	readyTimeout, pollInterval = timeout, time.Millisecond
	t.Cleanup(func() { readyTimeout, pollInterval = before, beforeInterval })
}

func createControlPlaneOn(t *testing.T, m *fakeNode, runID string) ([]Change, error, []string) {
	t.Helper()
	var log []string
	n := &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}
	changes, err := createControlPlane(t.Context(), n, testCluster, testControlPlane, uuid.MustParse(runID))
	return changes, err, log
}

func TestKubeadmConfig(t *testing.T) {
	want := `apiVersion: kubeadm.k8s.io/v1beta4
kind: InitConfiguration
nodeRegistration:
  name: "cp-1"
  criSocket: "unix:///var/run/containerd/containerd.sock"
---
apiVersion: kubeadm.k8s.io/v1beta4
kind: ClusterConfiguration
clusterName: "prod"
kubernetesVersion: "v1.37.3"
networking:
  podSubnet: "10.244.0.0/16"
  serviceSubnet: "10.96.0.0/12"
  dnsDomain: "cluster.local"
apiServer:
  certSANs:
    - "cp.example.com"
`
	if got := kubeadmConfig(testCluster, testControlPlane, containerdSocket, "v1.37.3"); got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}

	// A name kubeadm would read as a number, Pods on the control plane, an internal IP and a shared endpoint
	c := testCluster
	c.Name, c.ScheduleOnControlPlane, c.ControlPlaneEndpoint, c.ContainerRuntime = "1.10", true, "k8s.example.com:6443", clusters.RuntimeCRIO
	n := testControlPlane
	n.InternalIP = netip.MustParseAddr("10.0.0.5")
	want = `apiVersion: kubeadm.k8s.io/v1beta4
kind: InitConfiguration
nodeRegistration:
  name: "cp-1"
  criSocket: "unix:///var/run/crio/crio.sock"
  taints: []
  kubeletExtraArgs:
    - name: node-ip
      value: "10.0.0.5"
localAPIEndpoint:
  advertiseAddress: "10.0.0.5"
---
apiVersion: kubeadm.k8s.io/v1beta4
kind: ClusterConfiguration
clusterName: "1.10"
kubernetesVersion: "v1.37.3"
controlPlaneEndpoint: "k8s.example.com:6443"
networking:
  podSubnet: "10.244.0.0/16"
  serviceSubnet: "10.96.0.0/12"
  dnsDomain: "cluster.local"
apiServer:
  certSANs:
    - "cp.example.com"
`
	if got := kubeadmConfig(c, n, criSocket(c), "v1.37.3"); got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}
}

func TestCreateControlPlane(t *testing.T) {
	quickPolls(t, time.Minute)
	m := newFakeNode()
	setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	// The control plane's Pods take a moment to turn ready
	m.notReady = 2
	changes, err, log := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
	if err != nil {
		t.Fatalf("createControlPlane: %v\n%s", err, strings.Join(log, "\n"))
	}
	// What kubeadm reset leaves, as it was before: the kernel settings, no images, and none of the directories
	// and the virtual links and CNI files, which the Pod network adds to
	want := []Change{{Kind: ChangeControlPlane, Path: containerdSocket, Value: "v1.37.3", Files: controlPlanePaths, Images: []string{}, Links: []string{"lo"}, CNI: []string{},
		Rules: []string{"-4 0:\tfrom all lookup local", "-4 32766:\tfrom all lookup main", "-4 32767:\tfrom all lookup default",
			"-6 0:\tfrom all lookup local", "-6 32766:\tfrom all lookup main"},
		Settings: map[string]string{"kernel.keys.root_maxbytes": "25000000", "kernel.keys.root_maxkeys": "1000000", "kernel.panic": "0",
			"kernel.panic_on_oops": "0", "vm.overcommit_memory": "0", "vm.panic_on_oom": "0", "net.ipv4.conf.all.route_localnet": "0",
			"kernel.timer_migration": "1", "kernel.unprivileged_bpf_disabled": "2"}},
		{Kind: ChangeObserver, Name: "velrod-observer"}}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v\nwant %+v", changes, want)
	}
	if m.kubeadmConfig != kubeadmConfig(testCluster, testControlPlane, containerdSocket, "v1.37.3") {
		t.Errorf("kubeadm init got:\n%s", m.kubeadmConfig)
	}
	// The images come first, and the join token stays out of the log
	pull := slices.Index(m.changed, "kubeadm config images pull --config /dev/stdin")
	if init := slices.Index(m.changed, "kubeadm init --config /dev/stdin --skip-token-print"); pull < 0 || init < pull {
		t.Errorf("ran %q", m.changed)
	}
	for _, line := range []string{`info   clusterName: "prod"`, "info   kubeadm join 10.0.0.1:6443 --token <value withheld> \\",
		"info The control plane is ready: etcd, the API server, the controller manager and the scheduler."} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}
	if m.notReady != 0 {
		t.Errorf("it stopped waiting with the Pods not ready %d more times", m.notReady)
	}
	// kubeadm init's join token goes, by its ID, so its secret stays out of the log
	if len(m.tokens) != 0 || !slices.Contains(m.changed, "kubeadm token delete initok") {
		t.Errorf("tokens %q, ran %q", m.tokens, m.changed)
	}
	if !m.observer {
		t.Errorf("Velrod's read-only account has no access in the cluster; ran %q", m.changed)
	}
}

// createWithKubectlFor creates the control plane with the setting that gives its SSH user, user, a kubeconfig.
func createWithKubectlFor(t *testing.T, m *fakeNode, user string) ([]Change, error, []string) {
	t.Helper()
	var log []string
	n := &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}
	c, cp := testCluster, testControlPlane
	c.KubectlForSSHUser, cp.SSHUser = true, user
	changes, err := createControlPlane(t.Context(), n, c, cp, uuid.MustParse("01a24117-0000-7000-8000-000000000000"))
	return changes, err, log
}

func TestGiveKubeconfig(t *testing.T) {
	const config = "/home/ops/.kube/config"
	setUp := func(t *testing.T, m *fakeNode) ([]Change, Change, []string) {
		t.Helper()
		quickPolls(t, time.Minute)
		packages := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		changes, err, log := createWithKubectlFor(t, m, "ops")
		if err != nil {
			t.Fatalf("createControlPlane: %v\n%s", err, strings.Join(log, "\n"))
		}
		if changes[len(changes)-1].Kind != ChangeKubeconfig {
			t.Fatalf("changes = %+v", changes)
		}
		return slices.Concat(packages, changes), changes[len(changes)-1], log
	}

	t.Run("a user without a ~/.kube", func(t *testing.T) {
		m := newFakeNode()
		before := snap(m)
		changes, given, _ := setUp(t, m)
		if want := (Change{Kind: ChangeKubeconfig, Name: "ops", Path: config, Files: []string{"/home/ops/.kube"}}); !reflect.DeepEqual(given, want) {
			t.Errorf("change = %+v, want %+v", given, want)
		}
		if m.files[config] != m.files[adminConf] || m.owners[config] != "ops:ops" || m.owners["/home/ops/.kube"] != "ops:ops" {
			t.Errorf("config %q, owners %q", m.files[config], m.owners)
		}
		// What kubectl cached as the user ran it goes with the rest
		m.files["/home/ops/.kube/cache/discovery/10.0.0.1_6443/servergroups.json"] = "{}"
		if log, err := rollBackOn(t, m, changes); err != nil {
			t.Fatalf("rollback: %v\n%s", err, strings.Join(log, "\n"))
		}
		if after := snap(m); !reflect.DeepEqual(after, before) {
			t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", after, before)
		}
	})

	t.Run("a user with a kubeconfig of its own", func(t *testing.T) {
		m := newFakeNode()
		m.files[config] = "another cluster's"
		before := snap(m)
		changes, given, log := setUp(t, m)
		if want := (Change{Kind: ChangeKubeconfig, Name: "ops", Path: config, Backup: config + ".velrod-01a24117"}); !reflect.DeepEqual(given, want) {
			t.Errorf("change = %+v, want %+v", given, want)
		}
		if m.files[given.Backup] != "another cluster's" || m.files[config] != m.files[adminConf] {
			t.Errorf("files %q", m.files)
		}
		if line := "info The kubeconfig ops had there is kept as " + given.Backup + ", and comes back when the setup is rolled back."; !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
		if _, err := rollBackOn(t, m, changes); err != nil {
			t.Fatal(err)
		}
		if after := snap(m); !reflect.DeepEqual(after, before) {
			t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", after, before)
		}
	})

	t.Run("what the user put in a ~/.kube setup made stays", func(t *testing.T) {
		m := newFakeNode()
		changes, _, _ := setUp(t, m)
		m.files["/home/ops/.kube/notes"] = "mine"
		if _, err := rollBackOn(t, m, changes); err != nil {
			t.Fatal(err)
		}
		if _, there := m.files[config]; there || m.files["/home/ops/.kube/notes"] != "mine" {
			t.Errorf("files %q", m.files)
		}
	})

	t.Run("an earlier try's copy that's still the same stays", func(t *testing.T) {
		m := newFakeNode()
		setUp(t, m)
		m.changed = nil
		s := &stageChanges{node: &node{s: m, sudo: true, log: func(runlog.Level, string) {}}, suffix: ".velrod-01a24117"}
		if err := s.giveKubeconfig(t.Context(), "ops"); err != nil || len(s.changes) != 0 || len(m.changed) != 0 {
			t.Errorf("err %v, changes %+v, ran %q", err, s.changes, m.changed)
		}
	})

	t.Run("root", func(t *testing.T) {
		quickPolls(t, time.Minute)
		m := newFakeNode()
		setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		changes, err, _ := createWithKubectlFor(t, m, "root")
		if err != nil || changes[len(changes)-1].Path != "/root/.kube/config" || m.owners["/root/.kube/config"] != "root:root" {
			t.Errorf("err %v, changes %+v", err, changes)
		}
	})

	t.Run("a user the node doesn't have", func(t *testing.T) {
		quickPolls(t, time.Minute)
		m := newFakeNode()
		setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		_, err, _ := createWithKubectlFor(t, m, "ghost")
		if err == nil || err.Error() != "couldn't find the home directory and group of ghost, to give it a kubeconfig" {
			t.Errorf("err = %v", err)
		}
	})
}

func TestCreateControlPlaneAfterAnEarlierTry(t *testing.T) {
	quickPolls(t, time.Minute)
	m := newFakeNode()
	before := snap(m)
	packages := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
	first, err, _ := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
	if err != nil {
		t.Fatal(err)
	}
	// The worker stopped before it recorded the stage done, so it runs again: kubeadm's leftovers go first
	m.changed = nil
	second, err, log := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
	if err != nil {
		t.Fatalf("second try: %v\n%s", err, strings.Join(log, "\n"))
	}
	if !strings.HasPrefix(m.changed[0], "kubeadm reset --force --cri-socket "+containerdSocket) || !slices.Contains(m.changed, "kubeadm init --config /dev/stdin --skip-token-print") {
		t.Errorf("ran %q", m.changed)
	}
	// The second try finds the first one's images, settings and directories, which undoing the first puts right
	// kubeadm's directories are there; the Pod network's aren't yet
	if len(second) != 2 || second[1].Kind != ChangeObserver || !slices.Equal(second[0].Files, controlPlanePaths[6:]) || len(second[0].Images) != len(controlPlaneImages) || second[0].Settings["kernel.panic"] != "10" {
		t.Errorf("second try's changes = %+v", second)
	}
	if _, err := rollBackOn(t, m, slices.Concat(packages, first), second); err != nil {
		t.Fatal(err)
	}
	if got := snap(m); !reflect.DeepEqual(got, before) {
		t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", got, before)
	}
}

func TestCreateControlPlaneFailures(t *testing.T) {
	t.Run("kubeadm init fails", func(t *testing.T) {
		quickPolls(t, time.Minute)
		m := newFakeNode()
		setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		m.fail["kubeadm init --config /dev/stdin --skip-token-print"] = "[wait-control-plane] the kube-apiserver didn't become healthy in time\n"
		changes, err, _ := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
		// What it got through is undone with it, and the record says it stopped part way
		if err == nil || !strings.Contains(err.Error(), "the kube-apiserver didn't become healthy in time") || len(changes) != 1 || changes[0].Kind != ChangeControlPlane ||
			!changes[0].Partial {
			t.Errorf("changes = %+v, err = %v", changes, err)
		}
	})
	t.Run("the control plane doesn't turn ready", func(t *testing.T) {
		quickPolls(t, 20*time.Millisecond)
		m := newFakeNode()
		setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
		m.notReady = -1
		changes, err, _ := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
		// kubeadm init finished, so the control plane was created, if not ready
		if err == nil || err.Error() != "the control plane wasn't ready in time after kubeadm init: etcd, kube-apiserver, kube-controller-manager and kube-scheduler aren't ready; "+
			"crictl ps -a on the node lists its containers" || len(changes) != 1 || changes[0].Partial {
			t.Errorf("changes = %+v, err = %v", changes, err)
		}
	})
}

func TestRollBackTheControlPlane(t *testing.T) {
	quickPolls(t, time.Minute)
	for name, prepare := range map[string]func(m *fakeNode){
		"on a fresh node": func(*fakeNode) {},
		// An image, and a directory kubeadm makes, that were there before stay
		"keeping what was there": func(m *fakeNode) {
			m.images = []string{"sha256:own"}
			m.files["/var/log/pods"] = "directory"
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newFakeNode()
			prepare(m)
			before := snap(m)
			packages := setUpOn(t, m, clusters.RuntimeContainerd, "01a24117-0000-7000-8000-000000000000")
			afterPackages := snap(m)
			controlPlane, err, _ := createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000")
			if err != nil {
				t.Fatal(err)
			}
			// The control plane alone, as setup's newest change, puts the node back as the Packages stage left it
			if _, err := rollBackOn(t, m, controlPlane); err != nil {
				t.Fatal(err)
			}
			if got := snap(m); !reflect.DeepEqual(got, afterPackages) {
				t.Errorf("after undoing the control plane:\n%+v\nwant:\n%+v", got, afterPackages)
			}
			if !slices.Contains(m.rules, "-A INPUT -p tcp --dport 22 -j ACCEPT") {
				t.Errorf("the server's own rule is gone: %q", m.rules)
			}

			// Then all of setup, as a rollback does
			if controlPlane, err, _ = createControlPlaneOn(t, m, "01a24117-0000-7000-8000-000000000000"); err != nil {
				t.Fatal(err)
			}
			if _, err := rollBackOn(t, m, slices.Concat(packages, controlPlane)); err != nil {
				t.Fatal(err)
			}
			if got := snap(m); !reflect.DeepEqual(got, before) {
				t.Errorf("after the rollback:\n%+v\nwant, as before setup:\n%+v", got, before)
			}
		})
	}
}
