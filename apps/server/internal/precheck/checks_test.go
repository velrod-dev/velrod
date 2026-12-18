package precheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

func testCluster() clusters.Cluster {
	return clusters.Cluster{
		KubernetesVersion: "1.37",
		ContainerRuntime:  clusters.RuntimeContainerd,
		CNI:               clusters.CNIFlannel,
		PodNetworkCIDR:    netip.MustParsePrefix("10.244.0.0/16"),
		ServiceCIDR:       netip.MustParsePrefix("10.96.0.0/12"),
	}
}

// healthy is the Debian 13 VM's facts, with a static address and every download and kernel option there.
func healthy(t *testing.T) facts {
	t.Helper()
	f := probeOutput(t)
	f.addrs[1].dynamic = false
	// Set up for Kubernetes: br_netfilter loaded for good, IPv4 forwarding on for good, bridged traffic through iptables
	f.loaded["br_netfilter"], f.bootModules["br_netfilter"] = true, true
	f.sysctl["net.ipv4.ip_forward"], f.sysctlBoot["net.ipv4.ip_forward"] = "1", "1"
	for _, p := range bridgeParams {
		f.sysctl[p] = "1"
	}
	for _, d := range slices.Concat(downloads(testCluster()), downloads(clusters.Cluster{ContainerRuntime: clusters.RuntimeCRIO, CNI: clusters.CNICilium})) {
		f.reach[d.host] = "ok"
	}
	for _, o := range strings.Split(kernelOptionsPattern(), "|") {
		f.kconfig[o] = true
	}
	return f
}

func controlPlane() nodes.Node {
	return nodes.Node{Name: "control-plane-1", Role: nodes.RoleControlPlane}
}

func worker() nodes.Node {
	return nodes.Node{Name: "worker-1", Role: nodes.RoleWorker}
}

func TestHealthyNodePassesEveryCheck(t *testing.T) {
	for _, n := range []nodes.Node{controlPlane(), worker()} {
		results := evaluate(testCluster(), n, healthy(t), time.Second)
		var ids []string
		for _, r := range results {
			if r.Status != Passed {
				t.Errorf("%s %s: %s, %q", n.Role, r.Check, r.Status, r.Message)
			}
			if r.Title == "" || r.Message == "" {
				t.Errorf("%s has no title or message", r.Check)
			}
			if r.Fix != nil {
				t.Errorf("%s passed, but has a fix", r.Check)
			}
			ids = append(ids, r.Check)
		}
		if len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(ids) {
			t.Errorf("check IDs repeat: %v", ids)
		}
	}
}

func TestChecks(t *testing.T) {
	cases := []struct {
		name  string
		check string
		// change turns the healthy control plane into the case
		change func(c *clusters.Cluster, n *nodes.Node, f *facts, offset *time.Duration)
		want   Status
		// message holds this, when set
		message string
	}{
		{"container", "machine", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.virt = "lxc" }, Failed, "lxc container"},
		{"not apt-based", "os", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.apt, f.osName = false, "Fedora Linux 43"
		}, Failed, "this server runs Fedora Linux 43"},
		{"no systemd", "os", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.systemd = false }, Failed, "systemd"},
		{"no glibc", "os", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.glibc = "" }, Failed, "glibc"},
		{"glibc older than containerd's", "os", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.osCodename, f.osName, f.glibc = "bullseye", "Debian GNU/Linux 11 (bullseye)", "glibc 2.31"
		}, Failed, "need glibc 2.34 or newer, and this server has glibc 2.31."},
		{"glibc 2.34 exactly", "os", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.glibc = "glibc 2.34" }, Passed, ""},
		{"CRI-O doesn't need containerd's glibc", "os", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.ContainerRuntime, f.glibc = clusters.RuntimeCRIO, "glibc 2.31"
		}, Passed, ""},
		{"Ubuntu derivative", "os", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.osID, f.osLike, f.osCodename = "linuxmint", "ubuntu debian", "noble"
		}, Passed, ""},
		{"interrupted install", "packages", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.dpkgBroken = true }, Failed, "dpkg --configure -a"},
		{"arm64", "arch", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.arch = "aarch64" }, Passed, "arm64"},
		{"32-bit ARM", "arch", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.arch = "armv7l" }, Failed, "armv7l"},
		{"old kernel for Cilium", "kernel", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.CNI, f.kernel = clusters.CNICilium, "5.4.0-200-generic"
		}, Failed, "Cilium needs Linux 5.10"},
		{"long-term 5.4 kernel", "kernel", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.kernel = "5.4.0-200-generic" }, Passed, ""},
		{"kernel kubeadm warns about", "kernel", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.kernel = "5.8.0-1-amd64" }, Warning, "5.8.0-1-amd64"},
		{"kernel without kubeadm's options", "kernel-features", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			delete(f.kconfig, "MEMCG")
			delete(f.kconfig, "NETFILTER_XT_TARGET_REDIRECT")
			delete(f.kconfig, "IP_NF_TARGET_REDIRECT")
		}, Failed, "kubeadm requires CONFIG_MEMCG and CONFIG_NETFILTER_XT_TARGET_REDIRECT"},
		{"either name for REDIRECT", "kernel-features", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			delete(f.kconfig, "NETFILTER_XT_TARGET_REDIRECT")
		}, Passed, ""},
		{"kernel without Cilium's options", "kernel-features", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.CNI = clusters.CNICilium
			delete(f.kconfig, "DEBUG_INFO_BTF")
		}, Failed, "Cilium requires CONFIG_DEBUG_INFO_BTF"},
		{"no kernel config", "kernel-features", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.kconfigSource = "" }, Warning, "kubeadm checks them"},
		{"cgroup v1", "cgroups", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.cgroupFS = "tmpfs" }, Failed, "cgroup v1"},
		{"Flannel without br_netfilter", "modules", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			delete(f.modules, "br_netfilter")
		}, Failed, "Flannel doesn't start"},
		{"Cilium without br_netfilter", "modules", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.CNI = clusters.CNICilium
			delete(f.modules, "br_netfilter")
		}, Passed, ""},
		{"no overlay", "modules", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { delete(f.modules, "overlay") }, Warning, "containerd stores"},
		{"one CPU on a control plane", "cpus", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.cpus = 1 }, Failed, "at least 2 CPUs"},
		{"one CPU on a worker", "cpus", func(_ *clusters.Cluster, n *nodes.Node, f *facts, _ *time.Duration) { *n, f.cpus = worker(), 1 }, Passed, ""},
		{"1 GB on a control plane", "memory", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.memKB = 990000 }, Failed, "this server has 967 MB"},
		{"1 GB on a worker", "memory", func(_ *clusters.Cluster, n *nodes.Node, f *facts, _ *time.Duration) { *n, f.memKB = worker(), 990000 }, Warning, "967 MB"},
		{"disk nearly full", "disk", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.disk = disk{sizeKB: 100 << 20, availKB: 10 << 20, mount: "/"}
		}, Failed, "is 90% full"},
		{"small disk", "disk", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.disk = disk{sizeKB: 8 << 20, availKB: 3 << 20, mount: "/var"}
		}, Warning, "Only 3.0 GB is free on the disk holding /var"},
		{"swap", "swap", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.swapKB = 2 << 20 }, Failed, "Swap is on (2.0 GB), and the kubelet won't start"},
		{"swap at the next boot", "swap", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.fstabSwap = true }, Failed, "/etc/fstab turns it on again"},
		{"forwarding off", "forwarding", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.sysctl["net.ipv4.ip_forward"] = "0"
		}, Failed, "IPv4 forwarding is off. kubeadm won't"},
		{"forwarding off after a restart", "forwarding", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.sysctlBoot["net.ipv4.ip_forward"] = ""
		}, Failed, "nothing turns it on at boot"},
		{"forwarding set off at boot", "forwarding", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.sysctlBoot["net.ipv4.ip_forward"] = "0"
		}, Failed, "nothing turns it on at boot"},
		{"forwarding unknown", "forwarding", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.sysctl["net.ipv4.ip_forward"] = ""
		}, Warning, "Couldn't read"},
		{"br_netfilter not loaded", "modules", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.loaded["br_netfilter"] = false }, Failed, "br_netfilter isn't loaded"},
		{"br_netfilter not at boot", "modules", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.bootModules["br_netfilter"] = false
		}, Failed, "nothing loads it at boot"},
		{"bridged traffic hidden from iptables", "modules", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.sysctlBoot["net.bridge.bridge-nf-call-iptables"] = "0"
		}, Failed, "net.bridge.bridge-nf-call-iptables is 0"},
		// Cilium needs none of it
		{"Cilium without br_netfilter", "modules", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.CNI, f.loaded["br_netfilter"], f.bootModules["br_netfilter"] = clusters.CNICilium, false, false
		}, Passed, "overlay is available."},
		{"Kubernetes set up before", "existing-kubernetes", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.k8sFiles = []string{"/etc/kubernetes/kubelet.conf", "/var/lib/etcd"}
		}, Failed, "found /etc/kubernetes/kubelet.conf and 1 more"},
		{"older kubeadm installed", "existing-kubernetes", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["kubeadm"] = "1.35.4-1.1"
		}, Failed, "kubeadm 1.35.4-1.1 is installed, from Kubernetes 1.35. Setup would replace it with 1.37, which a rollback couldn't undo"},
		// apt won't downgrade it, so setup would fail
		{"newer kubelet installed, held", "existing-kubernetes", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["kubelet"], f.held["kubelet"] = "1.38.0-1.1", true
		}, Failed, "kubelet 1.38.0-1.1 is installed, from Kubernetes 1.38."},
		{"crictl from another release", "existing-kubernetes", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["cri-tools"] = "1.36.0-1.1"
		}, Failed, "cri-tools 1.36.0-1.1 is installed, from Kubernetes 1.36."},
		{"same kubeadm installed", "existing-kubernetes", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["kubeadm"] = "1.37.1-1.1"
		}, Passed, "kubeadm 1.37.1-1.1 is installed already"},
		// As kubeadm's install guide leaves them
		{"same release held", "existing-kubernetes", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			for _, pkg := range []string{"kubeadm", "kubelet", "kubectl"} {
				f.packages[pkg], f.held[pkg] = "1.37.1-1.1", true
			}
		}, Failed, "kubeadm, kubelet and kubectl are held, so apt won't let setup bring them to the latest 1.37 release."},
		{"distribution's Docker", "runtime", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["docker.io"] = "26.1.5+dfsg1-9"
		}, Failed, "The distribution's Docker, docker.io 26.1.5+dfsg1-9, is installed. Velrod installs containerd and runc from their projects' releases, and removing Docker's would remove Docker"},
		{"Docker Engine", "runtime", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["docker-ce"], f.packages["containerd.io"] = "5:29.1.2-1~debian.13~trixie", "2.4.2-4~debian.13~trixie"
		}, Failed, "Docker Engine, docker-ce 5:29.1.2-1~debian.13~trixie, is installed."},
		{"distribution's containerd", "runtime", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["containerd"], f.packages["runc"] = "1.7.24~ds1-6", "1.1.15+ds1-2"
		}, Warning, "Setup removes containerd 1.7.24~ds1-6 and runc 1.1.15+ds1-2, and installs containerd and runc from their projects' releases instead."},
		{"Docker's containerd", "runtime", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.packages["containerd.io"] = "2.4.2-4~debian.13~trixie"
		}, Warning, "Setup removes containerd.io 2.4.2-4~debian.13~trixie,"},
		{"CRI-O beside containerd", "runtime", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.sockets = []string{"/var/run/crio/crio.sock"}
		}, Warning, "CRI-O is installed too"},
		{"older CRI-O", "runtime", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.ContainerRuntime, f.packages["cri-o"] = clusters.RuntimeCRIO, "1.36.2-1.1"
		}, Warning, "replaces it with 1.37"},
		{"API server port taken", "ports", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.tcp = append(f.tcp, listener{port: 6443, process: "kube-apiserver"})
		}, Failed, "TCP 6443, for the API server, is used by kube-apiserver"},
		{"control plane port free to use on a worker", "ports", func(_ *clusters.Cluster, n *nodes.Node, f *facts, _ *time.Duration) {
			*n = worker()
			f.tcp = append(f.tcp, listener{port: 6443})
		}, Passed, ""},
		{"VXLAN port taken", "ports", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.udp = append(f.udp, listener{port: 8472})
		}, Failed, "UDP 8472, for Flannel's VXLAN network"},
		{"internal IP elsewhere", "address", func(_ *clusters.Cluster, n *nodes.Node, _ *facts, _ *time.Duration) {
			n.InternalIP = netip.MustParseAddr("192.168.1.9")
		}, Failed, "192.168.1.9, isn't an address of this server, which has 10.0.2.15"},
		{"internal IP on the server", "address", func(_ *clusters.Cluster, n *nodes.Node, _ *facts, _ *time.Duration) {
			n.InternalIP = netip.MustParseAddr("10.0.2.15")
		}, Passed, "the node's internal IP"},
		{"no default route", "address", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.defaultRoute, f.defaultSrc = false, netip.Addr{}
		}, Failed, "no default route"},
		{"control plane on DHCP", "address", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.addrs[1].dynamic = true }, Warning, "assigned by DHCP"},
		{"worker on DHCP", "address", func(_ *clusters.Cluster, n *nodes.Node, f *facts, _ *time.Duration) {
			*n = worker()
			f.addrs[1].dynamic = true
		}, Passed, ""},
		{"Service network overlaps", "networks", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.addrs = append(f.addrs, ifaddr{iface: "eth1", prefix: netip.MustParsePrefix("10.100.0.7/16")})
		}, Failed, "the Service network, 10.96.0.0/12, overlaps 10.100.0.0/16 on eth1"},
		{"Pod network overlaps a route", "networks", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.routes = append(f.routes, netip.MustParsePrefix("10.0.0.0/8"))
		}, Failed, "overlaps 10.0.0.0/8 on a route"},
		{"download blocked", "downloads", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.reach["registry.k8s.io"], f.reach["ghcr.io"] = "dns", "tcp"
		}, Failed, "registry.k8s.io, for the Kubernetes images, doesn't resolve; ghcr.io, for Flannel's images, doesn't answer on port 443"},
		{"slow lookups", "downloads", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.lookup["pkgs.k8s.io"], f.lookup["github.com"], f.lookup["ghcr.io"] = 5080*time.Millisecond, 1900*time.Millisecond, 10*time.Second
		}, Warning, "but looking up pkgs.k8s.io and ghcr.io took up to 10 seconds"},
		{"a slow lookup", "downloads", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.lookup["registry.k8s.io"] = 5080 * time.Millisecond
		}, Warning, "but looking up registry.k8s.io took 5 seconds. That usually means"},
		{"Cilium's registry", "downloads", func(c *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			c.CNI = clusters.CNICilium
			delete(f.reach, "quay.io")
		}, Failed, "quay.io, for Cilium"},
		{"clock ahead", "clock", func(_ *clusters.Cluster, _ *nodes.Node, _ *facts, offset *time.Duration) { *offset = 3 * time.Minute }, Warning, "3 minutes ahead of"},
		{"clock behind", "clock", func(_ *clusters.Cluster, _ *nodes.Node, _ *facts, offset *time.Duration) { *offset = -45 * time.Second }, Warning, "45 seconds behind"},
		{"no time sync", "clock", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.ntp, f.ntpOn = "no", "no" }, Warning, "Time sync is off"},
		{"time sync just turned off", "clock", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.ntpOn = "no" }, Warning, "Time sync is off"},
		{"unknown time sync", "clock", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.ntp, f.ntpOn = "no", "" }, Warning, "isn't synchronized"},
		{"time sync that can't sync", "clock", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) { f.ntp = "no" }, Warning, "reach its time servers, on UDP port 123"},
		{"ufw on a control plane", "firewall", func(_ *clusters.Cluster, _ *nodes.Node, f *facts, _ *time.Duration) {
			f.firewalls = []string{"ufw"}
		}, Warning, "ufw is active. Allow TCP 6443, TCP 10250 and UDP 8472"},
		{"firewalld on a Cilium worker", "firewall", func(c *clusters.Cluster, n *nodes.Node, f *facts, _ *time.Duration) {
			c.CNI, *n, f.firewalls = clusters.CNICilium, worker(), []string{"firewalld"}
		}, Warning, "Allow TCP 10250, TCP and UDP 30000-32767, TCP 4240 and UDP 8472"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, n, f, offset := testCluster(), controlPlane(), healthy(t), time.Second
			tc.change(&c, &n, &f, &offset)
			results := evaluate(c, n, f, offset)
			i := slices.IndexFunc(results, func(r Result) bool { return r.Check == tc.check })
			if i < 0 {
				t.Fatalf("no %s result", tc.check)
			}
			r := results[i]
			if r.Status != tc.want || !strings.Contains(r.Message, tc.message) {
				t.Errorf("%s: %s, %q; want %s, containing %q", tc.check, r.Status, r.Message, tc.want, tc.message)
			}
		})
	}
}

func TestFixes(t *testing.T) {
	cases := []struct {
		name  string
		check string
		// change turns the healthy control plane into the case
		change func(f *facts, offset *time.Duration)
		// want is nil when the result is up to a person to fix
		want *Fix
	}{
		{"interrupted install", "packages", func(f *facts, _ *time.Duration) { f.dpkgBroken = true }, &Fix{
			Summary:      "Finishes the interrupted installation, keeping any config files changed on the server.",
			Commands:     []string{apt.WaitForLock("DEBIAN_FRONTEND=noninteractive dpkg --configure -a --force-confdef --force-confold")},
			Irreversible: "An installation, once finished, can't be interrupted again.",
		}},
		// Undoing it holds them again, after setup's rollback releases the hold it made
		{"held Kubernetes packages", "existing-kubernetes", func(f *facts, _ *time.Duration) {
			f.packages["kubeadm"], f.packages["kubectl"], f.held["kubeadm"], f.held["kubectl"] = "1.37.1-1.1", "1.37.1-1.1", true, true
		}, &Fix{
			Summary:  "Releases the hold on kubeadm and kubectl, which setup puts back once it's installed them.",
			Commands: []string{apt.WaitForLock("apt-mark unhold kubeadm kubectl")},
			Undo:     []string{apt.WaitForLock("apt-mark hold kubeadm kubectl")},
		}},
		{"Kubernetes from another release", "existing-kubernetes", func(f *facts, _ *time.Duration) { f.packages["kubeadm"] = "1.36.7-1.1" }, nil},
		// Undoing it turns back on the swap that was on, and uncomments just the entries it commented out
		{"swap", "swap", func(f *facts, _ *time.Duration) { f.swapKB, f.swaps = 1<<20, []string{"/swapfile"} }, &Fix{
			Summary: "Turns swap off now, and comments it out of /etc/fstab, marked as Velrod's, so it stays off after a restart.",
			Commands: []string{"swapoff -a",
				`sed -E -i '/^[^#[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+swap([[:space:]]|$)/ s/^/# Turned off by Velrod: /' /etc/fstab`},
			Undo: []string{`sed -i 's/^# Turned off by Velrod: //' /etc/fstab`, "grep -q '^/swapfile ' /proc/swaps || swapon '/swapfile'"},
		}},
		{"swap only at the next boot", "swap", func(f *facts, _ *time.Duration) { f.fstabSwap = true }, &Fix{
			Summary: "Turns swap off now, and comments it out of /etc/fstab, marked as Velrod's, so it stays off after a restart.",
			Commands: []string{"swapoff -a",
				`sed -E -i '/^[^#[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+swap([[:space:]]|$)/ s/^/# Turned off by Velrod: /' /etc/fstab`},
			Undo: []string{`sed -i 's/^# Turned off by Velrod: //' /etc/fstab`},
		}},
		{"forwarding off", "forwarding", func(f *facts, _ *time.Duration) { f.sysctl["net.ipv4.ip_forward"] = "0" }, &Fix{
			Summary: "Turns IPv4 forwarding on, now and at every boot, in a file of Velrod's: /etc/sysctl.d/99-velrod-ip-forward.conf.",
			Commands: []string{
				`printf '%s\n' '# Written by Velrod: Kubernetes needs IPv4 forwarding.' 'net.ipv4.ip_forward = 1' > /etc/sysctl.d/99-velrod-ip-forward.conf`,
				"sysctl -p /etc/sysctl.d/99-velrod-ip-forward.conf",
			},
			Undo: []string{"rm -f /etc/sysctl.d/99-velrod-ip-forward.conf", "sysctl -w net.ipv4.ip_forward=0"},
		}},
		{"br_netfilter not at boot", "modules", func(f *facts, _ *time.Duration) { f.bootModules["br_netfilter"] = false }, &Fix{
			Summary: "Loads br_netfilter now and at every boot, and lets iptables see bridged traffic, in files of Velrod's: " +
				"/etc/modules-load.d/velrod-br-netfilter.conf and /etc/sysctl.d/99-velrod-bridge.conf.",
			Commands: []string{
				"modprobe br_netfilter",
				`printf '%s\n' '# Written by Velrod: Flannel needs br_netfilter.' br_netfilter > /etc/modules-load.d/velrod-br-netfilter.conf`,
				`printf '%s\n' '# Written by Velrod: iptables sees bridged traffic, which kube-proxy needs.' 'net.bridge.bridge-nf-call-iptables = 1' 'net.bridge.bridge-nf-call-ip6tables = 1' > /etc/sysctl.d/99-velrod-bridge.conf`,
				"sysctl -p /etc/sysctl.d/99-velrod-bridge.conf",
			},
			// Loaded before, it stays loaded, with its parameters as they were
			Undo: []string{"rm -f /etc/modules-load.d/velrod-br-netfilter.conf /etc/sysctl.d/99-velrod-bridge.conf"},
		}},
		{"br_netfilter not loaded", "modules", func(f *facts, _ *time.Duration) {
			f.loaded["br_netfilter"], f.bootModules["br_netfilter"] = false, false
		}, &Fix{
			Summary: "Loads br_netfilter now and at every boot, and lets iptables see bridged traffic, in files of Velrod's: " +
				"/etc/modules-load.d/velrod-br-netfilter.conf and /etc/sysctl.d/99-velrod-bridge.conf.",
			Commands: []string{
				"modprobe br_netfilter",
				`printf '%s\n' '# Written by Velrod: Flannel needs br_netfilter.' br_netfilter > /etc/modules-load.d/velrod-br-netfilter.conf`,
				`printf '%s\n' '# Written by Velrod: iptables sees bridged traffic, which kube-proxy needs.' 'net.bridge.bridge-nf-call-iptables = 1' 'net.bridge.bridge-nf-call-ip6tables = 1' > /etc/sysctl.d/99-velrod-bridge.conf`,
				"sysctl -p /etc/sysctl.d/99-velrod-bridge.conf",
			},
			Undo: []string{"rm -f /etc/modules-load.d/velrod-br-netfilter.conf /etc/sysctl.d/99-velrod-bridge.conf",
				"modprobe -r br_netfilter || echo 'br_netfilter is in use, so it stays loaded until the next restart.'"},
		}},
		{"bridged traffic off", "modules", func(f *facts, _ *time.Duration) { f.sysctl["net.bridge.bridge-nf-call-iptables"] = "0" }, &Fix{
			Summary: "Loads br_netfilter now and at every boot, and lets iptables see bridged traffic, in files of Velrod's: " +
				"/etc/modules-load.d/velrod-br-netfilter.conf and /etc/sysctl.d/99-velrod-bridge.conf.",
			Commands: []string{
				"modprobe br_netfilter",
				`printf '%s\n' '# Written by Velrod: Flannel needs br_netfilter.' br_netfilter > /etc/modules-load.d/velrod-br-netfilter.conf`,
				`printf '%s\n' '# Written by Velrod: iptables sees bridged traffic, which kube-proxy needs.' 'net.bridge.bridge-nf-call-iptables = 1' 'net.bridge.bridge-nf-call-ip6tables = 1' > /etc/sysctl.d/99-velrod-bridge.conf`,
				"sysctl -p /etc/sysctl.d/99-velrod-bridge.conf",
			},
			Undo: []string{"rm -f /etc/modules-load.d/velrod-br-netfilter.conf /etc/sysctl.d/99-velrod-bridge.conf", "sysctl -w net.bridge.bridge-nf-call-iptables=0"},
		}},
		// A module that isn't there can't be loaded: it's up to a person
		{"br_netfilter missing", "modules", func(f *facts, _ *time.Duration) { f.modules["br_netfilter"] = false }, nil},
		{"time sync off, still synchronized", "clock", func(f *facts, _ *time.Duration) { f.ntpOn = "no" }, &Fix{
			Summary: "Turns time sync on.", Commands: []string{"timedatectl set-ntp true"}, Undo: []string{"timedatectl set-ntp false"},
		}},
		{"time sync off", "clock", func(f *facts, _ *time.Duration) { f.ntp, f.ntpOn = "no", "no" }, &Fix{
			Summary: "Turns time sync on.", Commands: []string{"timedatectl set-ntp true"}, Undo: []string{"timedatectl set-ntp false"},
		}},
		{"no time sync service", "clock", func(f *facts, _ *time.Duration) { f.ntp, f.ntpOn, f.canNTP = "no", "no", "no" }, &Fix{
			Summary:  "Installs systemd-timesyncd and turns time sync on.",
			Commands: []string{apt.Get + " update", apt.Get + " install systemd-timesyncd", "timedatectl set-ntp true"},
			Undo:     []string{"timedatectl set-ntp false", apt.Get + " purge systemd-timesyncd"},
		}},
		{"clock off with time sync off", "clock", func(f *facts, offset *time.Duration) { *offset, f.ntpOn = time.Hour, "no" }, &Fix{
			Summary: "Turns time sync on.", Commands: []string{"timedatectl set-ntp true"}, Undo: []string{"timedatectl set-ntp false"},
		}},
		// Time sync that's on can't be turned on: the server can't reach its time servers, or Velrod's clock is wrong
		{"time sync on but unsynchronized", "clock", func(f *facts, _ *time.Duration) { f.ntp = "no" }, nil},
		{"clock off with time sync on", "clock", func(_ *facts, offset *time.Duration) { *offset = time.Hour }, nil},
		{"firewall", "firewall", func(f *facts, _ *time.Duration) { f.firewalls = []string{"ufw"} }, nil},
		{"busy port", "ports", func(f *facts, _ *time.Duration) { f.tcp = append(f.tcp, listener{port: 6443}) }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, offset := healthy(t), time.Second
			tc.change(&f, &offset)
			results := evaluate(testCluster(), controlPlane(), f, offset)
			r := results[slices.IndexFunc(results, func(r Result) bool { return r.Check == tc.check })]
			if r.Status == Passed {
				t.Fatalf("%s passed: %q", tc.check, r.Message)
			}
			if !reflect.DeepEqual(r.Fix, tc.want) {
				t.Errorf("fix = %+v, want %+v", r.Fix, tc.want)
			}
		})
	}
}

func TestCheckIdentity(t *testing.T) {
	list := []nodes.Node{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}
	base := func(n int) *facts {
		return &facts{
			hostname:    fmt.Sprintf("host-%d", n),
			machineID:   fmt.Sprintf("machine-%d", n),
			productUUID: fmt.Sprintf("uuid-%d", n),
			macs:        []nic{{"eth0", fmt.Sprintf("52:54:00:00:00:0%d", n)}},
		}
	}
	check := func(probed []*facts, i int, want Status, contains ...string) {
		t.Helper()
		got := checkIdentity(list, probed, i)
		if got.Status != want {
			t.Errorf("%s: %s, %q; want %s", list[i].Name, got.Status, got.Message, want)
		}
		for _, c := range contains {
			if !strings.Contains(got.Message, c) {
				t.Errorf("%s: %q doesn't contain %q", list[i].Name, got.Message, c)
			}
		}
	}

	// b is a full clone of a; c only shares a host name with a; d couldn't be reached
	a, b, c := base(1), base(2), base(3)
	b.machineID, b.productUUID, b.macs = a.machineID, a.productUUID, a.macs
	c.hostname = a.hostname
	probed := []*facts{a, b, c, nil}
	check(probed, 0, Failed, "same product UUID and MAC address 52:54:00:00:00:01 as b,", "give the virtual machine a new UUID and a new MAC address", "same machine ID too")
	check(probed, 1, Failed, "as a,")
	check(probed, 2, Warning, "host name, host-1, as a.")

	// Different firmware UUIDs and MAC addresses, but /etc/machine-id copied from a template: kubeadm doesn't mind
	a, b = base(1), base(2)
	b.machineID = a.machineID
	check([]*facts{a, b, nil, nil}, 0, Warning, "same machine ID, from /etc/machine-id, as b,", "Kubernetes doesn't need it to differ", "systemd-machine-id-setup")
	// The machine ID's fix isn't one for the UUID or MAC address
	if got := checkIdentity(list, []*facts{a, b, nil, nil}, 0); strings.Contains(got.Message, "UUID") || strings.Contains(got.Message, "MAC") {
		t.Errorf("a machine ID warning mentions the UUID or MAC address: %q", got.Message)
	}

	// Both warnings at once
	b.hostname = a.hostname
	check([]*facts{a, b, nil, nil}, 1, Warning, "same machine ID", "same host name, host-1, as a.")

	// Only the MAC address: the fix names only it
	a, b = base(1), base(2)
	b.macs = a.macs
	check([]*facts{a, b, nil, nil}, 0, Failed, "same MAC address 52:54:00:00:00:01 as b,", "give the virtual machine a new MAC address in the hypervisor.")

	// Of two nodes with the same machine ID or host name, only the later gets the fix, named for itself
	fix := func(probed []*facts, i int) *Fix {
		t.Helper()
		return checkIdentity(list, probed, i).Fix
	}
	newID := []string{"rm -f /etc/machine-id /run/machine-id /var/lib/dbus/machine-id", "systemd-machine-id-setup", "ln -sf /etc/machine-id /var/lib/dbus/machine-id"}
	rename := []string{"[ -e /etc/hosts.velrod-bak ] || cp -p /etc/hosts /etc/hosts.velrod-bak", "hostnamectl set-hostname 'b'",
		`sed -i -E 's/^(127\.0\.1\.1[[:space:]]+).*/\1b/' /etc/hosts`}
	// Undoing them puts back what this node had, copied or not
	undoID := []string{`printf '%s\n' 'machine-1' > /etc/machine-id`}
	undoRename := []string{"hostnamectl set-hostname 'host-1'", "if [ -e /etc/hosts.velrod-bak ]; then mv -f /etc/hosts.velrod-bak /etc/hosts; fi"}
	a, b = base(1), base(2)
	b.machineID = a.machineID
	if got := fix([]*facts{a, b, nil, nil}, 0); got != nil {
		t.Errorf("the earlier node has a fix: %+v", got)
	}
	if got, want := fix([]*facts{a, b, nil, nil}, 1), (&Fix{Summary: "Gives this server a new machine ID, then restarts it so every service uses the new ID.", Commands: newID, Restart: true,
		Undo: undoID, UndoRestart: true}); !reflect.DeepEqual(got, want) {
		t.Errorf("machine ID fix = %+v, want %+v", got, want)
	}
	b.machineID, b.hostname = base(2).machineID, a.hostname
	if got, want := fix([]*facts{a, b, nil, nil}, 1), (&Fix{Summary: "Renames it b, its node name.", Commands: rename, Undo: undoRename}); !reflect.DeepEqual(got, want) {
		t.Errorf("host name fix = %+v, want %+v", got, want)
	}
	b.machineID = a.machineID
	want := &Fix{Summary: "Gives this server a new machine ID and renames it b, its node name, then restarts it so every service uses the new ID.",
		Commands: slices.Concat(newID, rename), Restart: true, Undo: slices.Concat(undoID, undoRename), UndoRestart: true}
	if got := fix([]*facts{a, b, nil, nil}, 1); !reflect.DeepEqual(got, want) {
		t.Errorf("both fixes = %+v, want %+v", got, want)
	}
	// A clone with the same product UUID needs a new one first: regenerating the machine ID would copy it again
	b.productUUID = a.productUUID
	if got := fix([]*facts{a, b, nil, nil}, 1); got != nil {
		t.Errorf("a clone has a fix: %+v", got)
	}

	// An empty product UUID, where the firmware has none, matches nothing
	a, b = base(1), base(2)
	a.productUUID, b.productUUID = "", ""
	check([]*facts{a, b, nil, nil}, 1, Passed)
}

func TestCheckHostKeys(t *testing.T) {
	list := []nodes.Node{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}
	// a and c are clones that kept their keys; b shares only a key type with them; d couldn't be reached
	keys := [][]string{
		{"ssh-ed25519 AAAA1", "ecdsa-sha2-nistp256 AAAA2"},
		{"ssh-ed25519 AAAA3", "ecdsa-sha2-nistp256 AAAA4"},
		{"ssh-ed25519 AAAA5", "ecdsa-sha2-nistp256 AAAA2"},
		nil,
	}
	// The keys from before are kept, and undoing the fix puts them back
	commands := []string{"[ -d /etc/ssh/velrod-host-keys-before ] || { install -d -m 0700 /etc/ssh/velrod-host-keys-before && cp -p /etc/ssh/ssh_host_* /etc/ssh/velrod-host-keys-before/; }",
		"rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub", "ssh-keygen -A", "systemctl try-reload-or-restart ssh.service"}
	undo := []string{"rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub",
		"mv /etc/ssh/velrod-host-keys-before/ssh_host_* /etc/ssh/ && rmdir /etc/ssh/velrod-host-keys-before", "systemctl try-reload-or-restart ssh.service"}
	for _, c := range []struct {
		i        int
		want     Status
		contains string
		fixed    bool
	}{
		{0, Warning, "the same SSH host keys as c, which a cloned server keeps unless they're made again. Either could pose as the other to anything " +
			"that logs in over SSH, Velrod included. Velrod's fix gives c new ones, and this server keeps its own.", false},
		{1, Passed, "Its SSH host keys differ from the other nodes'.", false},
		// The later of the two gets the fix, so a control plane, which comes first, keeps its keys
		{2, Warning, "the same SSH host keys as a, which", true},
	} {
		got := checkHostKeys(list, keys, c.i)
		if got.Check != HostKeysCheck || got.Status != c.want || !strings.Contains(got.Message, c.contains) {
			t.Errorf("%s: %s %s, %q; want %s containing %q", list[c.i].Name, got.Check, got.Status, got.Message, c.want, c.contains)
		}
		if c.fixed != (got.Fix != nil) || c.fixed && (!slices.Equal(got.Fix.Commands, commands) || !slices.Equal(got.Fix.Undo, undo) || got.Fix.Restart ||
			!strings.Contains(got.Fix.Summary, "records the new key")) {
			t.Errorf("%s: fix = %+v, want one: %v", list[c.i].Name, got.Fix, c.fixed)
		}
	}
	// A node that shares them with an earlier and a later one gets the fix, and the message names both
	keys[1] = keys[0]
	if got := checkHostKeys(list, keys, 1); got.Fix == nil || !strings.Contains(got.Message, "as a and c,") {
		t.Errorf("b: %q, fix %+v; want it named with a and c, with a fix", got.Message, got.Fix)
	}
}

func TestLoginFailed(t *testing.T) {
	target := remote.Target{Address: "10.0.1.10", Port: 22, User: "ops"}
	key := func() ssh.PublicKey {
		k, _, _, _, err := ssh.ParseAuthorizedKey([]byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	cases := []struct {
		err  error
		want string
	}{
		{&remote.HostKeyError{Want: key(), Got: key()}, "host key has changed"},
		{fmt.Errorf("%w: ssh: unable to authenticate", remote.ErrAuth), "refused Velrod's key for ops. Run the authorize command on the server as ops"},
		{fmt.Errorf("%w: %w", remote.ErrUnreachable, &net.DNSError{Err: "no such host", Name: "nope", IsNotFound: true}), "Couldn't find 10.0.1.10"},
		{fmt.Errorf("%w: %w", remote.ErrUnreachable, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}), "refused the connection"},
		// A server that's off, on a network that knows it's gone
		{fmt.Errorf("%w: %w", remote.ErrUnreachable, &net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}), "There's no route to 10.0.1.10 on the network. Check the address"},
		{fmt.Errorf("%w: %w", remote.ErrUnreachable, context.DeadlineExceeded), "didn't answer in time"},
		{errors.New("ssh: handshake failed: EOF"), "Couldn't log in to 10.0.1.10 on port 22: ssh: handshake failed: EOF."},
		// What a port forward that accepts, then finds nothing listening, does
		{fmt.Errorf("log in to 10.0.1.10:22: ssh: handshake failed: %w", &net.OpError{Op: "read", Err: syscall.ECONNRESET}), "closed the connection before Velrod could log in"},
		// remote names the login first, which the message doesn't repeat
		{errors.New("log in to 10.0.1.10:22: ssh: no common algorithm"), "Couldn't log in to 10.0.1.10 on port 22: ssh: no common algorithm."},
	}
	for _, tc := range cases {
		got := loginFailed(target, tc.err)
		if got.Status != Failed || !strings.Contains(got.Message, tc.want) {
			t.Errorf("loginFailed(%v) = %q, want it to contain %q", tc.err, got.Message, tc.want)
		}
	}
}

func TestProbeScriptSyntax(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash isn't installed")
	}
	if out, err := exec.Command(bash, "-n", "-c", probeScript).CombinedOutput(); err != nil {
		t.Errorf("probe.sh: %v\n%s", err, out)
	}
}

func TestKernelOptionsPatternIsPlain(t *testing.T) {
	// It becomes part of a grep -E pattern in the script, so it holds only option names
	if p := kernelOptionsPattern(); !regexp.MustCompile(`^[A-Z0-9_]+(\|[A-Z0-9_]+)*$`).MatchString(p) {
		t.Errorf("pattern = %q", p)
	}
}

func TestShellQuote(t *testing.T) {
	if got, want := remote.Quote(`it's "x" $HOME`), `'it'\''s "x" $HOME'`; got != want {
		t.Errorf("shellQuote = %s, want %s", got, want)
	}
}

func TestDownloads(t *testing.T) {
	for _, c := range []struct {
		runtime clusters.Runtime
		cni     clusters.CNI
		want    []string
	}{
		{clusters.RuntimeContainerd, clusters.CNIFlannel, []string{"pkgs.k8s.io", "registry.k8s.io", "github.com", "release-assets.githubusercontent.com",
			"raw.githubusercontent.com", "ghcr.io"}},
		// Flannel's manifest comes from its release on GitHub, whatever the runtime
		{clusters.RuntimeCRIO, clusters.CNIFlannel, []string{"pkgs.k8s.io", "registry.k8s.io", "download.opensuse.org", "github.com",
			"release-assets.githubusercontent.com", "ghcr.io"}},
		// Cilium's chart, rendered with Helm, comes from its own servers
		{clusters.RuntimeCRIO, clusters.CNICilium, []string{"pkgs.k8s.io", "registry.k8s.io", "download.opensuse.org", "github.com", "get.helm.sh",
			"helm.cilium.io", "quay.io"}},
	} {
		var hosts []string
		for _, d := range downloads(clusters.Cluster{ContainerRuntime: c.runtime, CNI: c.cni}) {
			hosts = append(hosts, d.host)
		}
		if !slices.Equal(hosts, c.want) {
			t.Errorf("%s with %s: %v, want %v", c.runtime, c.cni, hosts, c.want)
		}
	}
}
