package precheck

import (
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/nodes"
)

// Status is how a check came out.
type Status string

const (
	Passed Status = "passed"
	// Warning means setup can go ahead, but something needs attention or setup will change it.
	Warning Status = "warning"
	// Failed means setup would fail, or would have to undo something on the server; fix it first.
	Failed Status = "failed"
)

// Result is the outcome of one check on one node. Message says what was found and, unless the check
// passed, what to do about it.
type Result struct {
	// Check identifies the check, like "memory"; Title names it for people, like "Memory".
	Check, Title string
	Status       Status
	Message      string
	// Fix is what Velrod can run to resolve a warning or failure; nil when it's up to a person
	Fix *Fix
}

// Fix is what Velrod can run on a node, as root and only once a person allows it, to resolve a result.
// It's kept with the result, so what runs is what the person saw.
type Fix struct {
	// Summary says what the fix does, in a sentence
	Summary string `json:"summary"`
	// Commands run in order, each as root, stopping at the first that fails
	Commands []string `json:"commands"`
	// Restart is whether the server restarts after the commands, to finish the fix
	Restart bool `json:"restart"`
}

func result(check, title string, status Status, format string, args ...any) Result {
	return Result{Check: check, Title: title, Status: status, Message: fmt.Sprintf(format, args...)}
}

// withFix returns r with the fix that resolves it.
func (r Result) withFix(summary string, restart bool, commands ...string) Result {
	r.Fix = &Fix{Summary: summary, Commands: commands, Restart: restart}
	return r
}

// node is what the checks of one node look at.
type node struct {
	cluster clusters.Cluster
	node    nodes.Node
	f       facts
	// clockOffset is how far the node's clock is ahead of Velrod's
	clockOffset time.Duration
}

func (n node) controlPlane() bool { return n.node.Role == nodes.RoleControlPlane }

// evaluate runs every check that needs only the node's own facts, in the order a person fixes things.
func evaluate(c clusters.Cluster, nd nodes.Node, f facts, clockOffset time.Duration) []Result {
	n := node{cluster: c, node: nd, f: f, clockOffset: clockOffset}
	return []Result{
		n.checkMachine(), n.checkOS(), n.checkPackages(), n.checkArch(), n.checkKernel(),
		n.checkKernelFeatures(), n.checkCgroups(), n.checkModules(), n.checkCPUs(), n.checkMemory(),
		n.checkDisk(), n.checkSwap(), n.checkForwarding(), n.checkExistingKubernetes(), n.checkRuntime(), n.checkPorts(),
		n.checkAddress(), n.checkNetworks(), n.checkDownloads(), n.checkClock(), n.checkFirewall(),
	}
}

func (n node) checkMachine() Result {
	const id, title = "machine", "Machine"
	if n.f.virt != "" && n.f.virt != "none" {
		return result(id, title, Failed, "This server is a %s container. Kubernetes needs a virtual or physical machine: "+
			"the kubelet and the container runtime manage the kernel's cgroups, modules and network settings, which a container can't.", n.f.virt)
	}
	return result(id, title, Passed, "A virtual or physical machine, not a container.")
}

// Releases Docker's apt repository, where containerd 2 comes from, has packages for (docs.docker.com, checked 2026-12-04)
var dockerReleases = map[string][]string{
	"debian": {"bookworm", "trixie"},
	"ubuntu": {"jammy", "noble", "resolute", "stonking"},
}

const dockerReleaseNames = "Debian 12 and 13, and Ubuntu 22.04, 24.04, 26.04 and 26.10"

// osFamily is debian or ubuntu for those and the distributions based on them.
func (f facts) osFamily() string {
	like := strings.Fields(f.osLike)
	switch {
	case f.osID == "ubuntu" || slices.Contains(like, "ubuntu"):
		return "ubuntu"
	case f.osID == "debian" || slices.Contains(like, "debian"):
		return "debian"
	}
	return ""
}

func (n node) checkOS() Result {
	const id, title = "os", "Operating system"
	name := cmp.Or(n.f.osName, "an unknown system")
	var problems []string
	if !n.f.apt {
		problems = append(problems, fmt.Sprintf("Velrod sets up apt-based Linux, such as Debian or Ubuntu, and this server runs %s.", name))
	}
	if !n.f.systemd {
		problems = append(problems, "Velrod runs Kubernetes under systemd, and this server doesn't use systemd as its init system.")
	}
	if n.f.glibc == "" {
		problems = append(problems, "kubeadm needs glibc, the GNU C library, which this server doesn't have.")
	}
	if n.f.apt && n.cluster.ContainerRuntime == clusters.RuntimeContainerd &&
		!slices.Contains(dockerReleases[n.f.osFamily()], n.f.osCodename) {
		problems = append(problems, fmt.Sprintf("Velrod installs containerd 2 from Docker's repository, which has packages for %s, but not for %s.",
			dockerReleaseNames, name))
	}
	if len(problems) > 0 {
		return result(id, title, Failed, "%s", strings.Join(problems, " "))
	}
	return result(id, title, Passed, "%s.", name)
}

func (n node) checkPackages() Result {
	const id, title = "packages", "Package manager"
	if n.f.dpkgBroken {
		// Without a terminal, dpkg can't ask about changed config files, so it keeps the server's own
		return result(id, title, Failed, "A package installation on this server was interrupted. Finish it with dpkg --configure -a, then check again.").
			withFix("Finishes the interrupted installation, keeping any config files changed on the server.", false,
				"DEBIAN_FRONTEND=noninteractive dpkg --configure -a --force-confdef --force-confold")
	}
	return result(id, title, Passed, "Ready to install packages.")
}

func (n node) checkArch() Result {
	const id, title = "arch", "CPU architecture"
	switch n.f.arch {
	case "x86_64":
		return result(id, title, Passed, "x86_64 (amd64).")
	case "aarch64":
		return result(id, title, Passed, "arm64.")
	}
	return result(id, title, Failed, "Velrod supports x86_64 and arm64 servers, and this one is %s.", cmp.Or(n.f.arch, "unknown"))
}

// Kernels kubeadm's SystemVerification check accepts without a warning (kubernetes/system-validators)
var kubeadmKernels = []*regexp.Regexp{
	regexp.MustCompile(`^5\.4.*$`),
	regexp.MustCompile(`^5\.10.*$`),
	regexp.MustCompile(`^5\.15.*$`),
	regexp.MustCompile(`^([6-9]|[1-9][0-9]+)\.([0-9]+)\.([0-9]+).*$`),
}

var kernelVersion = regexp.MustCompile(`^(\d+)\.(\d+)`)

// kernelAtLeast reports whether release, like "6.12.48+deb13-amd64", is major.minor or newer.
func kernelAtLeast(release string, major, minor int) bool {
	m := kernelVersion.FindStringSubmatch(release)
	if m == nil {
		return false
	}
	gotMajor, _ := strconv.Atoi(m[1])
	gotMinor, _ := strconv.Atoi(m[2])
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}

func (n node) checkKernel() Result {
	const id, title = "kernel", "Linux kernel"
	if n.f.kernel == "" {
		return result(id, title, Warning, "Couldn't read the kernel version.")
	}
	if n.cluster.CNI == clusters.CNICilium && !kernelAtLeast(n.f.kernel, 5, 10) {
		return result(id, title, Failed, "Cilium needs Linux 5.10 or newer, and this server runs %s. Upgrade its kernel, or use Flannel.", n.f.kernel)
	}
	if !slices.ContainsFunc(kubeadmKernels, func(re *regexp.Regexp) bool { return re.MatchString(n.f.kernel) }) {
		return result(id, title, Warning, "kubeadm supports the long-term kernels 5.4, 5.10 and 5.15, and any 6.x, so its system check will warn about %s. Setup can go ahead.", n.f.kernel)
	}
	return result(id, title, Passed, "Linux %s.", n.f.kernel)
}

// Kernel options kubeadm's SystemVerification check requires, and the cgroup v2 ones (kubernetes/system-validators)
var (
	kubeadmKernelOptions = []string{"NAMESPACES", "NET_NS", "PID_NS", "IPC_NS", "UTS_NS", "CPUSETS", "MEMCG", "INET",
		"EXT4_FS", "PROC_FS", "NETFILTER_XT_MATCH_COMMENT", "FAIR_GROUP_SCHED"}
	cgroupV2KernelOptions = []string{"CGROUPS", "CGROUP_BPF", "CGROUP_PIDS", "CGROUP_SCHED"}
	// Cilium's base, iptables masquerading and tunneling requirements (docs.cilium.io, 1.20)
	ciliumKernelOptions = []string{"BPF", "BPF_EVENTS", "BPF_SYSCALL", "NET_CLS_BPF", "BPF_JIT", "NET_CLS_ACT",
		"NET_SCH_INGRESS", "DEBUG_INFO_BTF", "CRYPTO_SHA1", "CGROUPS", "CGROUP_BPF", "PERF_EVENTS", "SCHEDSTATS",
		"NETFILTER_XT_SET", "IP_SET", "IP_SET_HASH_IP", "NETFILTER_XT_MATCH_COMMENT", "VXLAN", "GENEVE", "FIB_RULES",
		"NETFILTER_XT_MATCH_ADDRTYPE", "NETFILTER_XT_TARGET_CT"}
	// Flannel's default backend is VXLAN
	flannelKernelOptions = []string{"VXLAN"}
)

// kubeadm accepts either name for the REDIRECT target
var redirectOptions = []string{"NETFILTER_XT_TARGET_REDIRECT", "IP_NF_TARGET_REDIRECT"}

// kernelOptionsPattern is every option the probe reports, as alternatives for its grep
func kernelOptionsPattern() string {
	all := slices.Concat(kubeadmKernelOptions, cgroupV2KernelOptions, ciliumKernelOptions, flannelKernelOptions, redirectOptions)
	slices.Sort(all)
	return strings.Join(slices.Compact(all), "|")
}

func (n node) missingOptions(options []string) []string {
	var missing []string
	for _, o := range options {
		if !n.f.kconfig[o] {
			missing = append(missing, "CONFIG_"+o)
		}
	}
	return missing
}

func (n node) checkKernelFeatures() Result {
	const id, title = "kernel-features", "Kernel features"
	if n.f.kconfigSource == "" {
		return result(id, title, Warning, "Couldn't find the kernel's build configuration, so its features weren't checked. kubeadm checks them during setup.")
	}
	var problems []string
	kubeadm := n.missingOptions(slices.Concat(kubeadmKernelOptions, cgroupV2KernelOptions))
	if !slices.ContainsFunc(redirectOptions, func(o string) bool { return n.f.kconfig[o] }) {
		kubeadm = append(kubeadm, "CONFIG_"+redirectOptions[0])
	}
	if len(kubeadm) > 0 {
		problems = append(problems, fmt.Sprintf("kubeadm requires %s.", joinAnd(kubeadm)))
	}
	cni, cniOptions := "Flannel", flannelKernelOptions
	if n.cluster.CNI == clusters.CNICilium {
		cni, cniOptions = "Cilium", ciliumKernelOptions
	}
	if missing := n.missingOptions(cniOptions); len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("%s requires %s.", cni, joinAnd(missing)))
	}
	if len(problems) > 0 {
		return result(id, title, Failed, "The kernel was built without features Kubernetes needs: %s Use your distribution's standard kernel.", strings.Join(problems, " "))
	}
	return result(id, title, Passed, "Has the features kubeadm and %s require.", cni)
}

func (n node) checkCgroups() Result {
	const id, title = "cgroups", "Control groups"
	if n.f.cgroupFS == "cgroup2fs" {
		return result(id, title, Passed, "cgroup v2.")
	}
	return result(id, title, Failed, "This server uses cgroup v1, and since Kubernetes 1.35 the kubelet won't start on it. "+
		"Switch to cgroup v2, the default since Debian 11 and Ubuntu 21.10, for example by booting with systemd.unified_cgroup_hierarchy=1.")
}

func (n node) runtimeName() string {
	if n.cluster.ContainerRuntime == clusters.RuntimeCRIO {
		return "CRI-O"
	}
	return "containerd"
}

// Velrod's own files for what Flannel needs from the kernel, so it can tell what it wrote
const (
	brNetfilterModulesFile = "/etc/modules-load.d/velrod-br-netfilter.conf"
	bridgeSysctlFile       = "/etc/sysctl.d/99-velrod-bridge.conf"
)

// bridgeParams are what br_netfilter adds: whether iptables sees traffic crossing a bridge, as between Pods on a node
var bridgeParams = []string{"net.bridge.bridge-nf-call-iptables", "net.bridge.bridge-nf-call-ip6tables"}

func (n node) checkModules() Result {
	const id, title = "modules", "Kernel modules"
	flannel := n.cluster.CNI == clusters.CNIFlannel
	if flannel && !n.f.modules["br_netfilter"] {
		return result(id, title, Failed, "The br_netfilter module isn't available, and Flannel doesn't start without it. Install your distribution's standard kernel modules.")
	}
	if flannel {
		// Flannel needs br_netfilter loaded for good, with iptables seeing bridged traffic, which the module's default is
		var problems []string
		switch {
		case !n.f.loaded["br_netfilter"]:
			problems = append(problems, "br_netfilter isn't loaded, and Flannel won't start without it.")
		case !n.f.bootModules["br_netfilter"]:
			problems = append(problems, "br_netfilter is loaded, but nothing loads it at boot, so Flannel would stop working after a restart.")
		}
		for _, p := range bridgeParams {
			if n.f.sysctl[p] == "0" || n.f.sysctlBoot[p] == "0" {
				problems = append(problems, fmt.Sprintf("%s is 0, so iptables doesn't see traffic between Pods on the same node, and Services don't work for it.", p))
				break
			}
		}
		if len(problems) > 0 {
			r := result(id, title, Failed, "%s", strings.Join(problems, " "))
			return r.withFix(fmt.Sprintf("Loads br_netfilter now and at every boot, and lets iptables see bridged traffic, in files of Velrod's: %s and %s.",
				brNetfilterModulesFile, bridgeSysctlFile), false,
				"modprobe br_netfilter",
				`printf '%s\n' '# Written by Velrod: Flannel needs br_netfilter.' br_netfilter > `+brNetfilterModulesFile,
				`printf '%s\n' '# Written by Velrod: iptables sees bridged traffic, which kube-proxy needs.' '`+bridgeParams[0]+` = 1' '`+bridgeParams[1]+` = 1' > `+bridgeSysctlFile,
				"sysctl -p "+bridgeSysctlFile)
		}
	}
	if !n.f.modules["overlay"] {
		return result(id, title, Warning, "The overlay module isn't available, and %s stores container images with it. Install your distribution's standard kernel modules.", n.runtimeName())
	}
	if flannel {
		return result(id, title, Passed, "br_netfilter is loaded, now and at every boot, and overlay is available.")
	}
	return result(id, title, Passed, "overlay is available.")
}

func (n node) checkCPUs() Result {
	const id, title = "cpus", "CPUs"
	switch {
	case n.f.cpus == 0:
		return result(id, title, Warning, "Couldn't count the CPUs.")
	case n.controlPlane() && n.f.cpus < 2:
		return result(id, title, Failed, "kubeadm needs at least 2 CPUs on a control plane, and this server has 1.")
	}
	return result(id, title, Passed, "%d.", n.f.cpus)
}

// kubeadm's minimum for a control plane, a little under 2 GB since the kernel keeps some memory for itself
const minMemoryMB = 1700

func (n node) checkMemory() Result {
	const id, title = "memory", "Memory"
	switch {
	case n.f.memKB == 0:
		return result(id, title, Warning, "Couldn't read how much memory the server has.")
	case n.f.memKB/1024 >= minMemoryMB:
		return result(id, title, Passed, "%s.", formatKB(n.f.memKB))
	case n.controlPlane():
		return result(id, title, Failed, "kubeadm needs at least %d MB of memory on a control plane, and this server has %s. The Kubernetes docs recommend 2 GB or more.", minMemoryMB, formatKB(n.f.memKB))
	}
	return result(id, title, Warning, "This server has %s of memory. The Kubernetes docs recommend 2 GB or more per node, to leave room for workloads.", formatKB(n.f.memKB))
}

const (
	// The kubelet's default imagefs.available eviction threshold
	minDiskFreePercent = 15
	// Below this, the Kubernetes and network add-on images alone fill much of what's left
	lowDiskKB = 5 << 20
)

func (n node) checkDisk() Result {
	const id, title = "disk", "Disk space"
	d := n.f.disk
	switch {
	case d.sizeKB == 0:
		return result(id, title, Warning, "Couldn't read how much space is free.")
	case d.availKB*100 < d.sizeKB*minDiskFreePercent:
		return result(id, title, Failed, "The disk holding %s is %d%% full. Below %d%% free, the kubelet evicts Pods and the node takes no new ones, so free up space or grow the disk.",
			d.mount, 100-d.availKB*100/d.sizeKB, minDiskFreePercent)
	case d.availKB < lowDiskKB:
		return result(id, title, Warning, "Only %s is free on the disk holding %s, where container images and logs go. Kubernetes and its network add-on need a few GB of images.", formatKB(d.availKB), d.mount)
	}
	return result(id, title, Passed, "%s free on %s.", formatKB(d.availKB), d.mount)
}

func (n node) checkSwap() Result {
	const id, title = "swap", "Swap"
	var r Result
	switch {
	case n.f.swapKB > 0:
		r = result(id, title, Failed, "Swap is on (%s), and the kubelet won't start with swap on. Turn it off, and comment it out of /etc/fstab so it stays off after a restart.",
			formatKB(n.f.swapKB))
	case n.f.fstabSwap:
		r = result(id, title, Failed, "Swap is off, but /etc/fstab turns it on again at the next restart, and the kubelet won't start with it. Comment it out of /etc/fstab.")
	default:
		return result(id, title, Passed, "Off, and /etc/fstab doesn't turn it on.")
	}
	// Comments out each fstab entry whose type, the third field, is swap
	return r.withFix("Turns swap off now, and comments it out of /etc/fstab so it stays off after a restart, keeping a copy as /etc/fstab.velrod-bak.", false,
		"swapoff -a",
		`sed -E -i.velrod-bak '/^[^#[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+swap([[:space:]]|$)/ s/^/# /' /etc/fstab`)
}

// Velrod's own file for IPv4 forwarding; 99, so it comes after the distribution's files
const forwardingSysctlFile = "/etc/sysctl.d/99-velrod-ip-forward.conf"

func (n node) checkForwarding() Result {
	const id, title = "forwarding", "IPv4 forwarding"
	var r Result
	switch now, boot := n.f.sysctl["net.ipv4.ip_forward"], n.f.sysctlBoot["net.ipv4.ip_forward"]; {
	case now == "":
		return result(id, title, Warning, "Couldn't read whether IPv4 forwarding is on.")
	case now != "1":
		// kubeadm's preflight check FileContent--proc-sys-net-ipv4-ip_forward
		r = result(id, title, Failed, "IPv4 forwarding is off. kubeadm won't set up a node without it, and Pods couldn't reach beyond their node.")
	case boot != "1":
		r = result(id, title, Failed, "IPv4 forwarding is on, but nothing turns it on at boot, so it would be off after a restart. "+
			"Something turned it on since the server started, as Docker does.")
	default:
		return result(id, title, Passed, "On, now and at every boot.")
	}
	return r.withFix("Turns IPv4 forwarding on, now and at every boot, in a file of Velrod's: "+forwardingSysctlFile+".", false,
		`printf '%s\n' '# Written by Velrod: Kubernetes needs IPv4 forwarding.' 'net.ipv4.ip_forward = 1' > `+forwardingSysctlFile,
		"sysctl -p "+forwardingSysctlFile)
}

var minorVersion = regexp.MustCompile(`^(\d+\.\d+)`)

func minorOf(version string) string {
	if m := minorVersion.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	return version
}

func (n node) checkExistingKubernetes() Result {
	const id, title = "existing-kubernetes", "Existing Kubernetes"
	if files := n.f.k8sFiles; len(files) > 0 {
		found := files[0]
		if len(files) > 1 {
			found += fmt.Sprintf(" and %d more", len(files)-1)
		}
		return result(id, title, Failed, "Kubernetes was set up on this server before: found %s. Velrod sets up servers without Kubernetes, so remove it with kubeadm reset, or use another server.", found)
	}
	for _, pkg := range []string{"kubeadm", "kubelet", "kubectl"} {
		version, ok := n.f.packages[pkg]
		if !ok {
			continue
		}
		if minorOf(version) != n.cluster.KubernetesVersion {
			return result(id, title, Warning, "%s %s is installed, so setup replaces kubelet, kubeadm and kubectl with %s.", pkg, version, n.cluster.KubernetesVersion)
		}
		return result(id, title, Passed, "%s %s is installed already, and no cluster is set up.", pkg, version)
	}
	return result(id, title, Passed, "None found.")
}

var majorVersion = regexp.MustCompile(`^(?:\d+:)?(\d+)\.`)

func (n node) checkRuntime() Result {
	const id, title = "runtime", "Container runtime"
	f := n.f
	var warnings []string
	if n.cluster.ContainerRuntime == clusters.RuntimeContainerd {
		if _, ok := f.packages["docker.io"]; ok {
			return result(id, title, Failed, "The distribution's Docker package, docker.io, is installed. It conflicts with containerd 2 from Docker's repository, which Velrod installs, "+
				"and replacing it would remove Docker. Remove docker.io, or use another server.")
		}
		var distro []string
		for _, pkg := range []string{"containerd", "runc", "podman-docker"} {
			if version, ok := f.packages[pkg]; ok {
				distro = append(distro, pkg+" "+version)
			}
		}
		if len(distro) > 0 {
			warnings = append(warnings, fmt.Sprintf("Setup removes %s, which conflict with containerd 2 from Docker's repository, as Docker's install guide says.", joinAnd(distro)))
		}
		if version, ok := f.packages["containerd.io"]; ok {
			if m := majorVersion.FindStringSubmatch(version); m != nil && m[1] == "1" {
				warnings = append(warnings, fmt.Sprintf("containerd.io %s is installed, and setup upgrades it to containerd 2.", version))
			}
		}
		if _, ok := f.packages["docker-ce"]; ok {
			warnings = append(warnings, "Docker Engine is installed. Kubernetes will share its containerd, and Docker's containers keep running beside the cluster's.")
		}
		if slices.Contains(f.sockets, "/var/run/crio/crio.sock") {
			warnings = append(warnings, "CRI-O is installed too. Setup points kubeadm and the kubelet at containerd.")
		}
	} else {
		if version, ok := f.packages["cri-o"]; ok && minorOf(version) != n.cluster.KubernetesVersion {
			warnings = append(warnings, fmt.Sprintf("CRI-O %s is installed, and setup replaces it with %s, to match Kubernetes.", version, n.cluster.KubernetesVersion))
		}
		if slices.Contains(f.sockets, "/run/containerd/containerd.sock") {
			warnings = append(warnings, "containerd is installed too, perhaps with Docker. Setup points kubeadm and the kubelet at CRI-O.")
		}
	}
	if slices.Contains(f.sockets, "/var/run/cri-dockerd.sock") {
		warnings = append(warnings, fmt.Sprintf("cri-dockerd is installed too. Setup points kubeadm and the kubelet at %s.", n.runtimeName()))
	}
	if len(warnings) > 0 {
		return result(id, title, Warning, "%s", strings.Join(warnings, " "))
	}
	return result(id, title, Passed, "Nothing conflicts with %s.", n.runtimeName())
}

type port struct {
	number  int
	purpose string
}

// ports the node's Kubernetes components listen on, which must be free before setup
func (n node) ports() (tcp, udp []port) {
	if n.controlPlane() {
		tcp = []port{{6443, "the API server"}, {2379, "etcd"}, {2380, "etcd"}, {10257, "kube-controller-manager"}, {10259, "kube-scheduler"}}
	}
	tcp = append(tcp, port{10250, "the kubelet"}, port{10256, "kube-proxy"})
	if n.cluster.CNI == clusters.CNICilium {
		tcp = append(tcp, port{4240, "Cilium's health checks"})
	}
	return tcp, []port{{8472, n.cniName() + "'s VXLAN network"}}
}

func (n node) cniName() string {
	if n.cluster.CNI == clusters.CNICilium {
		return "Cilium"
	}
	return "Flannel"
}

func busyPorts(protocol string, want []port, listening []listener) []string {
	var busy []string
	for _, p := range want {
		i := slices.IndexFunc(listening, func(l listener) bool { return l.port == p.number })
		if i < 0 {
			continue
		}
		s := fmt.Sprintf("%s %d, for %s", protocol, p.number, p.purpose)
		if proc := listening[i].process; proc != "" {
			s += fmt.Sprintf(", is used by %s", proc)
		}
		busy = append(busy, s)
	}
	return busy
}

func (n node) checkPorts() Result {
	const id, title = "ports", "Ports"
	tcp, udp := n.ports()
	busy := slices.Concat(busyPorts("TCP", tcp, n.f.tcp), busyPorts("UDP", udp, n.f.udp))
	if len(busy) > 0 {
		return result(id, title, Failed, "Ports Kubernetes needs are in use: %s. Stop what uses them, or use another server.", strings.Join(busy, "; "))
	}
	numbers := func(ps []port) []string {
		out := make([]string, len(ps))
		for i, p := range slices.SortedFunc(slices.Values(ps), func(a, b port) int { return a.number - b.number }) {
			out[i] = strconv.Itoa(p.number)
		}
		return out
	}
	return result(id, title, Passed, "TCP %s, and UDP %s, are free.", joinAnd(numbers(tcp)), joinAnd(numbers(udp)))
}

// address is the IP the node uses in the cluster, and the interface it's on.
func (n node) address() (ifaddr, bool) {
	want := n.node.InternalIP
	if !want.IsValid() {
		want = n.f.defaultSrc
	}
	for _, a := range n.f.addrs {
		if a.prefix.Addr() == want {
			return a, true
		}
	}
	return ifaddr{}, false
}

func (n node) checkAddress() Result {
	const id, title = "address", "Cluster address"
	if len(n.f.addrs) == 0 {
		return result(id, title, Warning, "Couldn't read the server's addresses.")
	}
	a, ok := n.address()
	switch {
	case !ok && n.node.InternalIP.IsValid():
		var have []string
		for _, a := range n.f.addrs {
			if !a.prefix.Addr().IsLoopback() {
				have = append(have, a.prefix.Addr().String())
			}
		}
		return result(id, title, Failed, "The node's internal IP, %s, isn't an address of this server, which has %s. Change the node's internal IP.",
			n.node.InternalIP, cmp.Or(joinAnd(have), "no other addresses"))
	case !ok:
		return result(id, title, Failed, "This server has no default route, so kubeadm can't tell which of its addresses to use. Set the node's internal IP.")
	case n.controlPlane() && a.dynamic:
		return result(id, title, Warning, "%s, on %s, was assigned by DHCP. kubeadm writes the control plane's address into its certificates, so it must not change: "+
			"reserve it in your DHCP server, or make it static.", a.prefix.Addr(), a.iface)
	case n.node.InternalIP.IsValid():
		return result(id, title, Passed, "%s, on %s: the node's internal IP.", a.prefix.Addr(), a.iface)
	}
	return result(id, title, Passed, "%s, on %s: the address of its default route.", a.prefix.Addr(), a.iface)
}

func (n node) checkNetworks() Result {
	const id, title = "networks", "Network overlap"
	type local struct {
		prefix netip.Prefix
		where  string
	}
	var locals []local
	for _, a := range n.f.addrs {
		if !a.prefix.Addr().IsLoopback() {
			locals = append(locals, local{a.prefix.Masked(), a.iface})
		}
	}
	for _, r := range n.f.routes {
		locals = append(locals, local{r, "a route"})
	}
	var problems []string
	for _, cluster := range []struct {
		name   string
		prefix netip.Prefix
	}{{"Pod network", n.cluster.PodNetworkCIDR}, {"Service network", n.cluster.ServiceCIDR}} {
		for _, l := range locals {
			if cluster.prefix.Overlaps(l.prefix) {
				problems = append(problems, fmt.Sprintf("the %s, %s, overlaps %s on %s", cluster.name, cluster.prefix, l.prefix, l.where))
				break
			}
		}
	}
	if len(problems) > 0 {
		return result(id, title, Failed, "The cluster's networks clash with this server's: %s. Traffic to those addresses would go to the wrong place, so create the cluster with other networks.",
			strings.Join(problems, ", and "))
	}
	return result(id, title, Passed, "The Pod network, %s, and the Service network, %s, don't overlap the server's networks.", n.cluster.PodNetworkCIDR, n.cluster.ServiceCIDR)
}

type download struct {
	host, what string
}

// downloads are the hosts setup fetches packages and images from, on port 443
func downloads(c clusters.Cluster) []download {
	list := []download{{"pkgs.k8s.io", "the Kubernetes packages"}, {"registry.k8s.io", "the Kubernetes images"}, {"github.com", "the CNI plugins"}}
	if c.ContainerRuntime == clusters.RuntimeCRIO {
		list = append(list, download{"download.opensuse.org", "CRI-O"})
	} else {
		list = append(list, download{"download.docker.com", "containerd"})
	}
	if c.CNI == clusters.CNICilium {
		list = append(list, download{"quay.io", "Cilium"})
	} else {
		list = append(list, download{"ghcr.io", "Flannel"})
	}
	return list
}

// A lookup this slow waited on a name server that didn't answer: the resolver gives each 5 seconds before asking again
const slowLookup = 2 * time.Second

func (n node) checkDownloads() Result {
	const id, title = "downloads", "Internet access"
	var problems, hosts, slow []string
	var slowest time.Duration
	for _, d := range downloads(n.cluster) {
		hosts = append(hosts, d.host)
		if took := n.f.lookup[d.host]; took >= slowLookup {
			slow, slowest = append(slow, d.host), max(slowest, took)
		}
		switch n.f.reach[d.host] {
		case "ok":
		case "dns":
			problems = append(problems, fmt.Sprintf("%s, for %s, doesn't resolve", d.host, d.what))
		default:
			problems = append(problems, fmt.Sprintf("%s, for %s, doesn't answer on port 443", d.host, d.what))
		}
	}
	if len(problems) > 0 {
		return result(id, title, Failed, "Setup can't download what it needs: %s. Check the server's DNS and outgoing firewall.", strings.Join(problems, "; "))
	}
	if len(slow) > 0 {
		took := "took"
		if len(slow) > 1 {
			took = "took up to"
		}
		return result(id, title, Warning, "Reaches %s, but looking up %s %s %s. That usually means one of the server's name servers didn't answer "+
			"and the lookup waited for it, as lookups during setup will too. Check the name servers in /etc/resolv.conf.",
			joinAnd(hosts), joinAnd(slow), took, formatDuration(slowest))
	}
	return result(id, title, Passed, "Reaches %s.", joinAnd(hosts))
}

// Clocks further apart than this can make certificates look not yet valid, or expired
const maxClockOffset = 30 * time.Second

func (n node) checkClock() Result {
	const id, title = "clock", "Clock"
	offset := n.clockOffset
	var r Result
	switch {
	case offset.Abs() > maxClockOffset:
		direction := "ahead of"
		if offset < 0 {
			direction = "behind"
		}
		r = result(id, title, Warning, "The clock is %s %s Velrod's. Nodes whose clocks disagree fail to verify each other's certificates, so turn on time sync, such as systemd-timesyncd.",
			formatDuration(offset.Abs()), direction)
	// A clock just left without time sync still counts as synchronized until it drifts
	case n.f.ntpOn == "no":
		r = result(id, title, Warning, "Time sync is off, so the clock will drift from the other nodes'. Turn it on, with systemd-timesyncd for example.")
	case n.f.ntp == "no" && n.f.ntpOn == "yes":
		return result(id, title, Warning, "Time sync is on, but the clock hasn't synchronized with a time server, so it will drift from the other nodes'. "+
			"Make sure the server can reach its time servers, on UDP port 123.")
	case n.f.ntp == "no":
		r = result(id, title, Warning, "The clock isn't synchronized with a time server, so it will drift from the other nodes'. Turn on time sync, such as systemd-timesyncd.")
	default:
		return result(id, title, Passed, "Within %s of Velrod's.", formatDuration(maxClockOffset))
	}
	// Only time sync that's off gets a fix: a synced clock far from Velrod's may be Velrod's that's wrong
	switch {
	case n.f.ntpOn != "no":
		return r
	case n.f.canNTP == "no":
		return r.withFix("Installs systemd-timesyncd and turns time sync on.", false,
			"apt-get update", "DEBIAN_FRONTEND=noninteractive apt-get install -y systemd-timesyncd", "timedatectl set-ntp true")
	}
	return r.withFix("Turns time sync on.", false, "timedatectl set-ntp true")
}

func (n node) checkFirewall() Result {
	const id, title = "firewall", "Firewall"
	// The ports other nodes reach this one on; the rest only listen for the node itself
	allow := []string{"TCP 6443", "TCP 10250"}
	if !n.controlPlane() {
		allow = []string{"TCP 10250", "TCP and UDP 30000-32767"}
	}
	if n.cluster.CNI == clusters.CNICilium {
		allow = append(allow, "TCP 4240")
	}
	allow = append(allow, "UDP 8472")
	ports := joinAnd(allow)
	if len(n.f.firewalls) > 0 {
		return result(id, title, Warning, "%s is active. Allow %s from the cluster's nodes, or they can't reach each other.", joinAnd(n.f.firewalls), ports)
	}
	return result(id, title, Passed, "Neither ufw nor firewalld is active. Firewalls outside the server, like cloud security groups, must allow %s between the nodes.", ports)
}

func formatKB(kb int64) string {
	mb := float64(kb) / 1024
	if mb < 1024 {
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.1f GB", mb/1024)
}

// formatDuration writes d in whole minutes, or in seconds when it's under two minutes.
func formatDuration(d time.Duration) string {
	if d < 2*time.Minute {
		return fmt.Sprintf("%d seconds", int(d.Round(time.Second).Seconds()))
	}
	return fmt.Sprintf("%d minutes", int(d.Round(time.Minute).Minutes()))
}

// joinAnd lists items as "a, b and c".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
