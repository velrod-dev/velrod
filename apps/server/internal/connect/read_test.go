package connect

import (
	"context"
	"io"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// testdata/lab.txt is read.sh's output on the control plane of a kubeadm cluster on Debian 13 VMs, Kubernetes 1.37.3,
// containerd and Flannel, with one worker.
func lab(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/lab.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeServer answers read.sh with the output given, noting how it was run.
type fakeServer struct {
	out      remote.Output
	cmd, ran string
}

func (f *fakeServer) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	f.cmd = cmd
	b, _ := io.ReadAll(stdin)
	f.ran = string(b)
	return f.out, nil
}

func TestReadScriptSyntax(t *testing.T) {
	if out, err := exec.Command("bash", "-n", "-c", readScript).CombinedOutput(); err != nil {
		t.Fatalf("read.sh: %v\n%s", err, out)
	}
}

func TestReadTheLabCluster(t *testing.T) {
	server := &fakeServer{out: remote.Output{Stdout: []byte(lab(t))}}
	got, err := Read(t.Context(), server, true)
	if err != nil {
		t.Fatal(err)
	}
	if server.cmd != "bash -s" || server.ran != readScript {
		t.Errorf("ran %q with read.sh %v, want bash -s", server.cmd, server.ran == readScript)
	}
	want := Found{
		Name: "Lab", Release: "v1.37.3", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []FoundNode{
			{Name: "cp-1", Role: nodes.RoleControlPlane, InternalIP: "192.168.122.254", MachineID: "65d793efbf794534bf0976ebd8397976",
				SystemUUID: "65d793ef-bf79-4534-bf09-76ebd8397976", Ready: true},
			{Name: "worker-1", Role: nodes.RoleWorker, InternalIP: "192.168.122.47", MachineID: "3f451e1a6a5c4bc6ba6064a4e18d5a4e",
				SystemUUID: "3f451e1a-6a5c-4bc6-ba60-64a4e18d5a4e", Ready: true},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestReadThroughSudoAndItsFailures(t *testing.T) {
	ctx := t.Context()
	server := &fakeServer{out: remote.Output{Stdout: []byte(lab(t))}}
	if _, err := Read(ctx, server, false); err != nil || server.cmd != "sudo -n bash -s" {
		t.Errorf("as another user: ran %q, err %v", server.cmd, err)
	}
	server.out = remote.Output{ExitCode: 1, Stderr: []byte("sudo: a password is required\n")}
	if _, err := Read(ctx, server, false); err == nil || !strings.Contains(err.Error(), "sudo: a password is required") {
		t.Errorf("sudo asking for a password: err = %v", err)
	}
	// The API server not answering is an error, since Velrod couldn't tell what the cluster is
	before, rest, _ := strings.Cut(lab(t), "=== version 0\n")
	_, after, _ := strings.Cut(rest, "=== kubeadm-config")
	down := before + "=== version 1\nThe connection to the server 192.168.122.254:6443 was refused - did you specify the right host or port?\n=== kubeadm-config" + after
	server.out = remote.Output{Stdout: []byte(down)}
	if _, err := Read(ctx, server, true); err == nil || !strings.Contains(err.Error(), "was refused") {
		t.Errorf("API server down: err = %v", err)
	}
	// A server without kubeadm's admin.conf isn't a control plane Velrod can read through
	server.out = remote.Output{Stdout: []byte(strings.Replace(lab(t), "=== admin.conf 0", "=== admin.conf 1", 1))}
	got, err := Read(ctx, server, true)
	if err != nil || len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "/etc/kubernetes/admin.conf") {
		t.Errorf("no admin.conf: %+v, %v", got, err)
	}
}

func TestFoundSaysWhatKeepsTheClusterOut(t *testing.T) {
	withCilium := func(mode, pool string) func(c *cluster) {
		return func(c *cluster) {
			c.daemonSets = []string{"cilium", "kube-proxy"}
			c.cilium = map[string]string{"ipam": mode, "cluster-pool-ipv4-cidr": pool}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(c *cluster)
		want   []string
		// check looks at the rest of what was found
		check func(f Found) bool
	}{
		{"no kubeadm config", func(c *cluster) { c.config = nil },
			[]string{"The cluster has no kubeadm-config ConfigMap, so kubeadm didn't make it, and Velrod connects clusters kubeadm made.",
				"Velrod couldn't find the cluster's Pod network."}, nil},
		{"an older Kubernetes", func(c *cluster) { c.release = "v1.34.6" },
			[]string{"The cluster runs Kubernetes 1.34.6, and Velrod manages 1.37, 1.36 and 1.35."}, nil},
		{"two control planes", func(c *cluster) { c.nodes[1].Metadata.Labels[controlPlaneRole] = "" },
			[]string{"The cluster has 2 control planes, cp-1 and worker-1, and Velrod manages clusters with one for now."}, nil},
		{"logged in to another server", func(c *cluster) { c.machineID = "0123456789abcdef0123456789abcdef" },
			[]string{"Velrod logged in to a server other than the cluster's control plane, cp-1, going by their machine IDs."}, nil},
		{"another runtime", func(c *cluster) { c.nodes[1].Status.NodeInfo.ContainerRuntimeVersion = "docker://29.1.2" },
			[]string{"worker-1 runs docker, and Velrod manages containerd and CRI-O."}, nil},
		{"two runtimes", func(c *cluster) { c.nodes[1].Status.NodeInfo.ContainerRuntimeVersion = "cri-o://1.37.0" },
			[]string{"The nodes run both containerd and CRI-O, and Velrod runs one container runtime on every node."}, nil},
		{"another Pod network add-on", func(c *cluster) { c.daemonSets = []string{"calico-node", "kube-proxy"} },
			[]string{"The cluster runs neither Flannel nor Cilium, the Pod network add-ons Velrod manages for now."}, nil},
		{"two Pod network add-ons", func(c *cluster) { c.daemonSets = append(c.daemonSets, "cilium") },
			[]string{"The cluster runs both Flannel and Cilium, and Velrod manages clusters with one Pod network add-on."}, nil},
		{"Cilium's own pool", withCilium("cluster-pool", "10.0.0.0/8"), nil,
			func(f Found) bool { return f.CNI == clusters.CNICilium && f.PodNetworkCIDR == "10.0.0.0/8" }},
		{"Cilium's default mode", withCilium("", "10.42.0.0/16"), nil, func(f Found) bool { return f.PodNetworkCIDR == "10.42.0.0/16" }},
		{"Cilium with Kubernetes IPAM", withCilium("kubernetes", "10.0.0.0/8"), nil, func(f Found) bool { return f.PodNetworkCIDR == "10.244.0.0/16" }},
		{"Cilium's several pools", withCilium("cluster-pool", "10.0.0.0/9 10.128.0.0/9"),
			[]string{"Cilium gives Pods IPs from several networks, 10.0.0.0/9 and 10.128.0.0/9, and Velrod manages clusters with one Pod network.",
				"Velrod couldn't find the cluster's Pod network."}, nil},
		{"Cilium's ENI mode", withCilium("eni", ""),
			[]string{"Cilium gives Pods IPs in its eni IPAM mode, and Velrod manages its cluster-pool and kubernetes modes.",
				"Velrod couldn't find the cluster's Pod network."}, nil},
		{"dual-stack", func(c *cluster) { c.config.Networking.PodSubnet = "10.244.0.0/16,fd00:10:244::/56" },
			[]string{"The cluster's Pod network is dual-stack, 10.244.0.0/16,fd00:10:244::/56, and Velrod manages IPv4 clusters for now."}, nil},
		{"IPv6", func(c *cluster) { c.config.Networking.ServiceSubnet = "fd00:10:96::/112" },
			[]string{"The cluster's Service network, fd00:10:96::/112, isn't an IPv4 network, and Velrod manages IPv4 clusters for now."}, nil},
		{"no apt", func(c *cluster) { c.apt = false },
			[]string{"The control plane has no apt-get, and Velrod manages servers that install packages with apt, such as Debian and Ubuntu."}, nil},
		{"kubeadm's defaults", func(c *cluster) {
			c.config.ClusterName, c.config.Networking.DNSDomain, c.config.Networking.ServiceSubnet = "", "", ""
		}, nil,
			func(f Found) bool {
				return f.Name == "kubernetes" && f.DNSDomain == "cluster.local" && f.ServiceCIDR == "10.96.0.0/12"
			}},
		{"workloads on the control plane", func(c *cluster) { c.nodes[0].Spec.Taints = nil }, nil,
			func(f Found) bool { return f.ScheduleOnControlPlane }},
		{"a worker that isn't ready", func(c *cluster) { c.nodes[1].Status.Conditions = nil }, nil,
			func(f Found) bool { return !f.Nodes[1].Ready && f.Nodes[0].Ready }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parse(lab(t))
			if err != nil {
				t.Fatal(err)
			}
			tc.change(&c)
			f := c.found()
			if !slices.Equal(f.Problems, tc.want) {
				t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(f.Problems, "\n"), strings.Join(tc.want, "\n"))
			}
			if tc.check != nil && !tc.check(f) {
				t.Errorf("found %+v", f)
			}
		})
	}
}

func TestMinor(t *testing.T) {
	for in, want := range map[string]string{"v1.37.3": "1.37", "v1.35.0-rc.1": "1.35", "1.36.2": "1.36", "": "", "v1": ""} {
		if got := minor(in); got != want {
			t.Errorf("minor(%q) = %q, want %q", in, got, want)
		}
	}
}
