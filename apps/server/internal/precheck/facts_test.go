package precheck

import (
	"net/netip"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"
)

// testdata/debian13.txt is probe.sh's output on a Debian 13 cloud VM.
func probeOutput(t *testing.T) facts {
	t.Helper()
	out, err := os.ReadFile("testdata/debian13.txt")
	if err != nil {
		t.Fatal(err)
	}
	return parseFacts(out)
}

func TestParseFacts(t *testing.T) {
	f := probeOutput(t)

	checks := []struct {
		name      string
		got, want any
	}{
		{"now", f.now, int64(1796335684)},
		{"os", [4]string{f.osID, f.osVersion, f.osCodename, f.osName}, [4]string{"debian", "13", "trixie", "Debian GNU/Linux 13 (trixie)"}},
		{"apt and systemd", [2]bool{f.apt, f.systemd}, [2]bool{true, true}},
		{"system", [5]string{f.glibc, f.virt, f.arch, f.kernel, f.cgroupFS}, [5]string{"glibc 2.41", "none", "x86_64", "6.12.118+deb13-cloud-amd64", "cgroup2fs"}},
		{"resources", [3]int64{int64(f.cpus), f.memKB, f.swapKB}, [3]int64{2, 2021552, 0}},
		{"disk", f.disk, disk{sizeKB: 20431752, availKB: 18941796, mount: "/"}},
		{"identity", [3]string{f.hostname, f.machineID, f.productUUID}, [3]string{"control-plane-1", "9746678dc90a4d9eba29bb11e0e07411", ""}},
		{"macs", f.macs, []nic{{"ens3", "52:54:00:12:34:56"}}},
		{"default route", [2]any{f.defaultRoute, f.defaultSrc}, [2]any{true, netip.MustParseAddr("10.0.2.15")}},
		{"modules", f.modules, map[string]bool{"br_netfilter": true, "overlay": true}},
		{"loaded and at boot", [2]map[string]bool{f.loaded, f.bootModules}, [2]map[string]bool{{}, {}}},
		{"swap in fstab", f.fstabSwap, false},
		// A parameter that doesn't exist yet, or isn't set at boot, is empty
		{"sysctl", [2]map[string]string{f.sysctl, f.sysctlBoot}, [2]map[string]string{
			{"net.ipv4.ip_forward": "0", "net.bridge.bridge-nf-call-iptables": "", "net.bridge.bridge-nf-call-ip6tables": ""},
			{"net.ipv4.ip_forward": "", "net.bridge.bridge-nf-call-iptables": "", "net.bridge.bridge-nf-call-ip6tables": ""},
		}},
		{"kernel config source", f.kconfigSource, "/boot/config-6.12.118+deb13-cloud-amd64"},
		{"ntp", [3]string{f.ntp, f.ntpOn, f.canNTP}, [3]string{"yes", "yes", "yes"}},
		{"host keys", len(f.hostKeys), 3},
		{"reach", [2]any{f.reach, f.lookup}, [2]any{map[string]string{"pkgs.k8s.io": "ok"}, map[string]time.Duration{"pkgs.k8s.io": 84 * time.Millisecond}}},
	}
	for _, c := range checks {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}

	wantAddrs := []ifaddr{
		{iface: "lo", prefix: netip.MustParsePrefix("127.0.0.1/8")},
		{iface: "ens3", prefix: netip.MustParsePrefix("10.0.2.15/24"), dynamic: true},
	}
	if !slices.Equal(f.addrs, wantAddrs) {
		t.Errorf("addrs = %v, want %v", f.addrs, wantAddrs)
	}
	// The default route isn't a network, and host routes get a full-length prefix
	wantRoutes := []netip.Prefix{netip.MustParsePrefix("10.0.2.0/24"), netip.MustParsePrefix("10.0.2.2/32"), netip.MustParsePrefix("10.0.2.3/32")}
	if !slices.Equal(f.routes, wantRoutes) {
		t.Errorf("routes = %v, want %v", f.routes, wantRoutes)
	}
	if !slices.Contains(f.tcp, listener{port: 22, process: "sshd"}) || !slices.Contains(f.tcp, listener{port: 53, process: "systemd-resolve"}) {
		t.Errorf("tcp = %v, want sshd on 22 and systemd-resolve on 53", f.tcp)
	}
	if !slices.Contains(f.udp, listener{port: 68, process: "systemd-network"}) {
		t.Errorf("udp = %v, want systemd-network on 68", f.udp)
	}
	// Modules (m) count as much as built-in options (y)
	for _, o := range []string{"MEMCG", "NETFILTER_XT_MATCH_COMMENT", "VXLAN"} {
		if !f.kconfig[o] {
			t.Errorf("kconfig[%s] = false, want true", o)
		}
	}
	if len(f.k8sFiles) != 0 || len(f.packages) != 0 || len(f.sockets) != 0 || f.dpkgBroken || len(f.firewalls) != 0 {
		t.Error("a fresh server has no Kubernetes files, runtime packages or sockets, interrupted installs or firewalls")
	}
}

func TestParseFactsSkipsUnknownAndBrokenLines(t *testing.T) {
	f := parseFacts([]byte("noise\nfuture=1\ncpus=abc\nswap=/swapfile 524284\nswap=/dev/sda2 1048572\ntcp=garbage\npackage=kubeadm 1.37.1-1.1\nheld=kubeadm\n"))
	if f.cpus != 0 {
		t.Errorf("cpus = %d, want 0 for a value that isn't a number", f.cpus)
	}
	if f.swapKB != 524284+1048572 {
		t.Errorf("swapKB = %d, want both swaps added up", f.swapKB)
	}
	if len(f.tcp) != 0 {
		t.Errorf("tcp = %v, want nothing from a line without a port", f.tcp)
	}
	if f.packages["kubeadm"] != "1.37.1-1.1" || !f.held["kubeadm"] || len(f.held) != 1 {
		t.Errorf("packages = %v, held %v", f.packages, f.held)
	}
}
