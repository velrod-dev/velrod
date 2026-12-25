package setup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const defaultContainerdConfig = "version = 4\n[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]\n  ShimCgroup = ''\n  SystemdCgroup = false\n"

// What containerd's archive holds, under /usr/local
var containerdFiles = []string{"/usr/local/bin/containerd", "/usr/local/bin/containerd-shim-runc-v2", "/usr/local/bin/ctr", "/usr/local/bin/containerd-stress"}

// fakeNode plays a Debian server for the commands the stages run as root: its packages, what its apt repositories
// offer, its files and services, what it can download, and containerd's and CRI-O's state. It records the commands
// that change it.
type fakeNode struct {
	installed map[string]string
	// repo holds what the apt repositories offer once the right ones are added: a version, and what else it installs
	repo     map[string]repoPackage
	files    map[string]string
	urls     map[string]string
	services map[string]string
	active   map[string]bool
	held     map[string]bool
	changed  []string
	// fail makes a changing command exit with status 100, printing what's given
	fail map[string]string
	// noCRI keeps containerd's CRI service off whatever its config says
	noCRI bool
	// The kernel's settings, the runtime's images, the iptables rules, one per line, its directories, and what's
	// mounted where, as mountinfo has them
	sysctl map[string]string
	images []string
	rules  []string
	dirs   map[string]bool
	mounts []string
	// clock is the node's, in seconds, and birth when each directory a package brought was made
	clock int64
	birth map[string]int64
	// kubeadmConfig is the config kubeadm init was last given; notReady is how many more times the control plane's
	// Pods report not ready, or -1 for ever
	kubeadmConfig string
	notReady      int
	// links are its virtual network links; applied is what kubectl applied to the cluster, and networkNotReady how
	// many more times the node or CoreDNS reports not ready once it has, or -1 for ever
	links           []string
	applied         string
	networkNotReady int
	// observer is whether Velrod's read-only account has its access in the cluster
	observer bool
	// ipRules are its routing rules by family, as ip rule lists them, and oneWay the kernel settings it won't put back
	ipRules map[string][]string
	oneWay  map[string]bool
	// helmValues are the --set flags Helm last rendered Cilium's chart with
	helmValues string
	// joinConfig is the config kubeadm join was last given, tokens the join tokens on a control plane, and tainted how
	// many more times the node, once joined, reports Cilium's taint, or -1 for ever
	joinConfig string
	// owners are who the files and directories given to a user belong to, as user:group
	owners  map[string]string
	tokens  []string
	tainted int
	// dns is CoreDNS's Pods, each name@node, and dnsTo the nodes a deleted one's replacement goes to in turn, then
	// worker-1; the replacement shows up a listing late
	dns     []string
	dnsTo   []string
	dnsLate bool
	// clusterNodes is how many nodes a control plane's API server lists, 1 unless a test says, and k8sNodes the Nodes a
	// test looks up one by one, by name, each with the fake server that runs it
	clusterNodes int
	k8sNodes     map[string]*fakeNode
	// machineID and systemUUID tell this server from others, as its kubelet reports them
	machineID, systemUUID string
}

// The join command a fake control plane prints for a token it creates
const fakeJoinCommand = "kubeadm join 10.0.0.1:6443 --token abcdef.0123456789abcdef --discovery-token-ca-cert-hash sha256:1a2b3c\n"

// The manifest of Cilium's chart, as the fake's Helm renders it
const fakeCiliumManifest = "kind: DaemonSet\nmetadata:\n  name: cilium\n"

// The manifest of Flannel's release, as the fake serves it
const fakeFlannelManifest = "kind: ConfigMap\ndata:\n  net-conf.json: |\n    {\n      \"Network\": \"10.244.0.0/16\",\n      \"Backend\": {\"Type\": \"vxlan\"}\n    }\n" +
	"---\nkind: DaemonSet\nspec:\n  template:\n    spec:\n      containers:\n      - args:\n        - --ip-masq\n        - --kube-subnet-mgr\n        command:\n        - /opt/bin/flanneld\n"

type repoPackage struct {
	version string
	// needs is the repository file that offers it, empty for the distribution's own
	needs string
	deps  []string
	// dirs are the directories it ships, which dpkg makes, and removes with it once they're empty
	dirs []string
}

const crioArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\ncri-o\n-----END PGP PUBLIC KEY BLOCK-----\n"
const kubernetesArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\nkubernetes\n-----END PGP PUBLIC KEY BLOCK-----\n"
const fakeContainerdUnit = "[Service]\nExecStart=/usr/local/bin/containerd\n"

// nodeNames are the names of the Nodes the control plane has, for messages
func (m *fakeNode) nodeNames() []string { return slices.Sorted(maps.Keys(m.k8sNodes)) }

// nodeInfo is what the server's kubelet reports in its Node's status about which server it is
func (m *fakeNode) nodeInfo() string {
	return fmt.Sprintf(`{"machineID":%q,"systemUUID":%q,"kubeletVersion":"v1.37.3"}`, m.machineID, m.systemUUID)
}

func newFakeNode() *fakeNode {
	m := &fakeNode{
		installed: map[string]string{"ca-certificates": "20250419", "curl": "8.14.1-2", "runc": "1.1.15+ds1-2"},
		repo: map[string]repoPackage{
			"cri-o":       {version: "1.37.0-1.1", needs: crioSources, deps: []string{"conntrack"}, dirs: []string{"/etc/cni", "/etc/cni/net.d", "/etc/crio", "/var/lib/crio"}},
			"conntrack":   {version: "1:1.4.8-2"},
			"curl":        {version: "8.14.1-2", deps: []string{"libcurl4t64"}},
			"libcurl4t64": {version: "8.14.1-2"},
			// As pkgs.k8s.io has them, the kubelet needing the CNI plugins' package
			"kubelet": {version: "1.37.3-1.1", needs: kubernetesSources, deps: []string{"kubernetes-cni"}},
			"kubeadm": {version: "1.37.3-1.1", needs: kubernetesSources},
			"kubectl": {version: "1.37.3-1.1", needs: kubernetesSources},
			// /opt is the server's, but no package of Debian's owns it
			"kubernetes-cni": {version: "1.9.1-1.1", needs: kubernetesSources, dirs: []string{"/etc/cni", "/etc/cni/net.d", "/opt", "/opt/cni", "/opt/cni/bin"}},
			"cri-tools":      {version: "1.37.0-1.1", needs: kubernetesSources},
			// The distribution's, and Docker's from a repository the server has already, for putting back what setup removes
			"runc":          {version: "1.1.15+ds1-2"},
			"containerd.io": {version: "2.4.2-4~debian.13~trixie"},
		},
		files: map[string]string{"/etc/apt/sources.list.d/debian.sources": "URIs: http://deb.debian.org/debian\n"},
		dns:   []string{"coredns-a@cp-1", "coredns-b@cp-1"},
		// Each server its own
		machineID:  strings.ReplaceAll(uuid.NewString(), "-", ""),
		systemUUID: uuid.NewString(),
		urls: map[string]string{
			"https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v1.37/deb/Release.key": crioArmoredKey,
			"https://pkgs.k8s.io/core:/stable:/v1.37/deb/Release.key":                              kubernetesArmoredKey,
			"https://raw.githubusercontent.com/containerd/containerd/v2.4.3/containerd.service":    fakeContainerdUnit,
			"https://raw.githubusercontent.com/containerd/containerd/v2.4.4/containerd.service":    fakeContainerdUnit,
			"https://github.com/containerd/containerd/releases/latest":                             "https://github.com/containerd/containerd/releases/tag/v2.4.3",
			"https://github.com/opencontainers/runc/releases/latest":                               "https://github.com/opencontainers/runc/releases/tag/v1.6.0",
			"https://github.com/flannel-io/flannel/releases/latest":                                "https://github.com/flannel-io/flannel/releases/tag/v0.28.11",
			"https://github.com/flannel-io/flannel/releases/download/v0.28.11/kube-flannel.yml":    fakeFlannelManifest,
			"https://github.com/cilium/cilium/releases/latest":                                     "https://github.com/cilium/cilium/releases/tag/v1.20.5",
			"https://github.com/helm/helm/releases/latest":                                         "https://github.com/helm/helm/releases/tag/v4.3.2",
		},
		services: map[string]string{},
		active:   map[string]bool{},
		held:     map[string]bool{},
		fail:     map[string]string{},
		sysctl: map[string]string{"kernel.keys.root_maxbytes": "25000000", "kernel.keys.root_maxkeys": "1000000", "kernel.panic": "0",
			"kernel.panic_on_oops": "0", "vm.overcommit_memory": "0", "vm.panic_on_oom": "0", "net.ipv4.conf.all.route_localnet": "0",
			"net.ipv4.ip_forward": "1", "kernel.timer_migration": "1", "kernel.unprivileged_bpf_disabled": "2"},
		// The server's own firewall rule, which outlasts the cluster
		rules: []string{"-A INPUT -p tcp --dport 22 -j ACCEPT"},
		// Debian's, which setup writes in or under
		owners: map[string]string{},
		dirs: map[string]bool{"/etc": true, "/etc/apt": true, "/etc/apt/keyrings": true, "/etc/apt/sources.list.d": true, "/usr": true,
			"/usr/local": true, "/usr/local/bin": true, "/usr/local/sbin": true, "/usr/local/lib": true, "/var": true, "/var/lib": true,
			"/var/tmp": true, "/opt": true, "/run": true},
		mounts: []string{"22 1 254:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw"},
		clock:  1796000000,
		birth:  map[string]int64{},
		links:  []string{"lo"},
		ipRules: map[string][]string{
			"-4": {"0:\tfrom all lookup local", "32766:\tfrom all lookup main", "32767:\tfrom all lookup default"},
			"-6": {"0:\tfrom all lookup local", "32766:\tfrom all lookup main"},
		},
		oneWay: map[string]bool{},
	}
	m.urls["https://get.helm.sh/helm-v4.3.2-linux-amd64.tar.gz"] = "helm 4.3.2"
	m.urls["https://get.helm.sh/helm-v4.3.2-linux-amd64.tar.gz.sha256sum"] = fmt.Sprintf("%x  helm-v4.3.2-linux-amd64.tar.gz\n", sha256.Sum256([]byte("helm 4.3.2")))
	m.release("containerd", "2.4.3")
	m.release("containerd", "2.4.4")
	m.release("runc", "1.6.0")
	return m
}

// release publishes a containerd or runc release for amd64, with its sums, as GitHub has them.
func (m *fakeNode) release(name, version string) {
	sum := func(content, file string) string {
		return fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(content)), file)
	}
	if name == "runc" {
		url := "https://github.com/opencontainers/runc/releases/download/v" + version + "/"
		m.urls[url+"runc.amd64"] = "runc " + version
		// Signed, with every architecture's
		m.urls[url+"runc.sha256sum"] = "-----BEGIN PGP SIGNED MESSAGE-----\n" + sum("runc "+version, "runc.amd64") + sum("other", "runc.arm64")
		return
	}
	file := fmt.Sprintf("containerd-%s-linux-amd64.tar.gz", version)
	url := fmt.Sprintf("https://github.com/containerd/containerd/releases/download/v%s/%s", version, file)
	m.urls[url] = "containerd " + version
	m.urls[url+".sha256sum"] = sum("containerd "+version, file)
}

func (m *fakeNode) Close() error { return nil }

var (
	grepRe          = regexp.MustCompile(`^grep -rqs (\S+) /etc/apt/sources.list /etc/apt/sources.list.d$`)
	grepFiles       = regexp.MustCompile(`^grep -rlsE ('[^']*') --include='\*\.list' --include='\*\.sources' /etc/apt/sources.list /etc/apt/sources.list.d$`)
	curlRe          = regexp.MustCompile(`^` + regexp.QuoteMeta(curl) + ` '([^']*)'$`)
	latestRe        = regexp.MustCompile(`^` + regexp.QuoteMeta(curl) + ` -I -o /dev/null -w '%\{url_effective\}' '([^']*)'$`)
	downloadRe      = regexp.MustCompile(`^` + regexp.QuoteMeta(curl) + ` -o '([^']*)' '([^']*)'$`)
	catRe           = regexp.MustCompile(`^cat ('[^']*')$`)
	cpRe            = regexp.MustCompile(`^cp -p ('[^']*') ('[^']*')$`)
	writeRe         = regexp.MustCompile(`^cat > ('[^']*') && chmod 0644 '[^']*'$`)
	sumRe           = regexp.MustCompile(`^cd '([^']*)' && sha256sum -c --strict '([^']*)'$`)
	runcSumRe       = regexp.MustCompile(`^cd '([^']*)' && grep ' (runc\.\w+)\$' runc.sha256sum \| sha256sum -c --strict -$`)
	listRe          = regexp.MustCompile(`^tar -tzf '([^']*)'$`)
	extractRe       = regexp.MustCompile(`^tar Cxzvf /usr/local '([^']*)'$`)
	installRe       = regexp.MustCompile(`^install -m 755 '([^']*)' (\S+)$`)
	existingRe      = regexp.MustCompile(`^for f in (.*); do if \[ -e "\$f" \]; then echo "\$f"; fi; done$`)
	restoreRe       = regexp.MustCompile(`^for f in (.*); do if \[ -e "\$f(\S+)" \]; then mv -f .*; else rm -f "\$f"; fi; done$`)
	mvRe            = regexp.MustCompile(`^mv -f ('[^']*') ('[^']*')$`)
	simulateRe      = regexp.MustCompile(`^apt-get -s -q purge (.+)$`)
	findRe          = regexp.MustCompile(`^find ('[^']*') -mindepth 1 -maxdepth 1 -print -quit$`)
	helmRe          = regexp.MustCompile(`^HELM_CACHE_HOME=\S+ HELM_CONFIG_HOME=\S+ HELM_DATA_HOME=\S+ (\S+)/linux-amd64/helm template cilium cilium --repo https://helm.cilium.io --version (\S+) --namespace kube-system --kube-version (\S+) (.*) 2>'[^']*'$`)
	ruleRe          = regexp.MustCompile(`^ip (-[46]) rule (add|del) priority (\d+) (.+)$`)
	keptRe          = regexp.MustCompile(`^start=(\d+); for p in (.+?); do dpkg-query -L`)
	markRe          = regexp.MustCompile(`^for f in (.+); do if \[ -d "\$\{f%/\*\}" \]; then touch "\$f"; fi; done$`)
	crictlRe        = regexp.MustCompile(`^crictl --config /dev/null --runtime-endpoint (\S+) --timeout 60s (.+)$`)
	resetRe         = regexp.MustCompile(`^kubeadm reset --force --cri-socket (\S+) --cleanup-tmp-dir$`)
	accountRe       = regexp.MustCompile(`^getent passwd '([^']*)' \| cut -d: -f6 && id -gn '[^']*'$`)
	cmpRe           = regexp.MustCompile(`^cmp -s ` + regexp.QuoteMeta(adminConf) + ` ('[^']*')$`)
	sameRe          = regexp.MustCompile(`^\[ -f ('[^']*') \] && cmp -s <\(grep -vE '[^']*' ` + regexp.QuoteMeta(adminConf) + `\) <\(grep -vE '[^']*' ('[^']*')\)$`)
	certificateData = regexp.MustCompile(`(?m)^ *client-(certificate|key)-data:.*\n`)
	giveRe          = regexp.MustCompile(`^(?:install -d -m 0700 -o '(\w+)' -g '(\w+)' ('[^']*') && )?install -m 0600 -o '(\w+)' -g '(\w+)' ` +
		regexp.QuoteMeta(adminConf) + ` ('[^']*')$`)
	cacheRe = regexp.MustCompile(`^rm -rf '([^']*)/cache' && if \[ -d '[^']*' \]; then rmdir --ignore-fail-on-non-empty '[^']*'; fi$`)
)

// homes are the users the fake node has, with their home directories; each one's group has its name
var homes = map[string]string{"root": "/root", "ops": "/home/ops"}

// What kubeadm init makes: the files reset removes, and the directories it leaves
var (
	kubeadmFiles = []string{adminConf, "/etc/kubernetes/kubelet.conf", "/etc/kubernetes/manifests/kube-apiserver.yaml", "/etc/kubernetes/pki/ca.crt",
		"/var/lib/etcd/member/snap/db", "/var/lib/kubelet/config.yaml"}
	controlPlaneImages = []string{"sha256:apiserver", "sha256:controller-manager", "sha256:scheduler", "sha256:proxy", "sha256:coredns", "sha256:pause", "sha256:etcd"}
)

// packageServices are the services packages bring, which go with them
var packageServices = map[string]string{"kubelet": "kubelet", "cri-o": "crio", "containerd.io": "containerd"}

// unquote undoes shellQuote
func unquote(s string) string {
	return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(s, "'"), "'"), `'\''`, "'")
}

func (m *fakeNode) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("1000\n")}, nil
	}
	inner, ok := strings.CutPrefix(cmd, "sudo -n bash -c ")
	if !ok {
		return remote.Output{}, fmt.Errorf("not run as root: %s", cmd)
	}
	inner = unquote(inner)
	if c, ok := strings.CutPrefix(inner, "exec 2>&1\n"); ok {
		m.changed = append(m.changed, c)
		// Nothing else holds the fake's apt locks, so a command waiting for one runs at once
		c = strings.TrimPrefix(strings.TrimPrefix(c, apt.WaitForLock("")), apt.WaitForLists(""))
		if out, fails := m.fail[c]; fails {
			return remote.Output{Stdout: []byte(out), ExitCode: 100}, nil
		}
		var in []byte
		if stdin != nil {
			in, _ = io.ReadAll(stdin)
		}
		return m.change(c, string(in)), nil
	}
	return m.read(inner), nil
}

func (m *fakeNode) read(c string) remote.Output {
	ok := func(s string) remote.Output { return remote.Output{Stdout: []byte(s)} }
	failed := remote.Output{ExitCode: 1}
	when := func(b bool) remote.Output {
		if b {
			return ok("")
		}
		return failed
	}
	switch {
	case c == kubeletSocketRead:
		// As its sed does: the value after the key, from the first file that has one
		for _, f := range []string{"/var/lib/kubelet/instance-config.yaml", "/var/lib/kubelet/config.yaml"} {
			for line := range strings.SplitSeq(m.files[f], "\n") {
				if v, found := strings.CutPrefix(line, "containerRuntimeEndpoint:"); found {
					return ok(strings.TrimSpace(v) + "\n")
				}
			}
		}
		return ok("")
	case strings.HasPrefix(c, "apt-cache madison "):
		// What the repository offers once it's added: its version, then the two patches before it, newest first
		name := strings.TrimPrefix(c, "apt-cache madison ")
		p, found := m.repo[name]
		if !found || p.needs == "" || m.files[p.needs] == "" {
			return ok("")
		}
		upstream, revision, _ := strings.Cut(p.version, "-")
		parts := strings.Split(upstream, ".")
		patch, _ := strconv.Atoi(parts[2])
		var out strings.Builder
		for v := patch; v >= 0 && v > patch-3; v-- {
			fmt.Fprintf(&out, "%10s | %s.%s.%d-%s | https://pkgs.k8s.io/core:/stable:/v1.37/deb  Packages\n", name, parts[0], parts[1], v, revision)
		}
		return ok(out.String())
	case strings.HasPrefix(c, "dpkg-query -W"):
		var out strings.Builder
		for _, name := range slices.Sorted(maps.Keys(m.installed)) {
			fmt.Fprintf(&out, "ii |%s|%s\n", name, m.installed[name])
		}
		// A package removed but not purged isn't installed
		out.WriteString("rc |oldpkg|1.0\n")
		return ok(out.String())
	case c == "dpkg --print-architecture":
		return ok("amd64\n")
	case grepFiles.MatchString(c):
		// The apt sources apt reads that match, as grep -l lists them
		re := regexp.MustCompile(unquote(grepFiles.FindStringSubmatch(c)[1]))
		var out []string
		for f, content := range m.files {
			if strings.HasPrefix(f, "/etc/apt/sources.list") && (strings.HasSuffix(f, ".list") || strings.HasSuffix(f, ".sources")) && re.MatchString(content) {
				out = append(out, f)
			}
		}
		slices.Sort(out)
		if len(out) == 0 {
			return failed
		}
		return ok(strings.Join(out, "\n") + "\n")
	case grepRe.MatchString(c):
		want := unquote(grepRe.FindStringSubmatch(c)[1])
		return when(slices.ContainsFunc(slices.Collect(maps.Values(m.files)), func(content string) bool { return strings.Contains(content, want) }))
	case curlRe.MatchString(c):
		if body, found := m.urls[curlRe.FindStringSubmatch(c)[1]]; found {
			return ok(body)
		}
		return remote.Output{ExitCode: 22}
	case latestRe.MatchString(c):
		if tag, found := m.urls[latestRe.FindStringSubmatch(c)[1]]; found {
			return ok(tag)
		}
		return remote.Output{ExitCode: 22}
	case catRe.MatchString(c):
		if content, exists := m.files[unquote(catRe.FindStringSubmatch(c)[1])]; exists {
			return ok(content)
		}
		return failed
	case listRe.MatchString(c):
		if _, exists := m.files[listRe.FindStringSubmatch(c)[1]]; !exists {
			return failed
		}
		return ok("bin/\nbin/containerd\nbin/containerd-shim-runc-v2\nbin/ctr\nbin/containerd-stress\n")
	case existingRe.MatchString(c):
		var out strings.Builder
		for _, f := range strings.Fields(existingRe.FindStringSubmatch(c)[1]) {
			if _, exists := m.files[unquote(f)]; exists || m.isDir(unquote(f)) {
				out.WriteString(unquote(f) + "\n")
			}
		}
		return ok(out.String())
	case findRe.MatchString(c):
		dir := unquote(findRe.FindStringSubmatch(c)[1])
		if !m.isDir(dir) {
			return failed
		}
		return ok(strings.Join(m.under(dir), "\n"))
	case c == "date +%s":
		m.clock++
		return ok(fmt.Sprintf("%d\n", m.clock))
	case keptRe.MatchString(c):
		// Each package's directories that were there before start, and the packages that own each
		sub := keptRe.FindStringSubmatch(c)
		start, _ := strconv.ParseInt(sub[1], 10, 64)
		var out strings.Builder
		for _, p := range strings.Fields(sub[2]) {
			for _, d := range m.repo[unquote(p)].dirs {
				if born, made := m.birth[d]; !m.isDir(d) || made && born >= start {
					continue
				}
				var owners []string
				for _, name := range slices.Sorted(maps.Keys(m.installed)) {
					if slices.Contains(m.repo[name].dirs, d) {
						owners = append(owners, name)
					}
				}
				fmt.Fprintf(&out, "%s\t%s\t%s\n", unquote(p), d, strings.Join(owners, ", "))
			}
		}
		return ok(out.String())
	case c == "cat /proc/self/mountinfo":
		return ok(strings.Join(m.mounts, "\n") + "\n")
	case c == containerdBin+" --version":
		if content, exists := m.files[containerdBin]; exists {
			return ok("containerd github.com/containerd/containerd/v2 v" + strings.TrimPrefix(content, "containerd ") + " 3a1b2c4d\n")
		}
		return remote.Output{ExitCode: 127}
	case c == runcBin+" --version":
		if content, exists := m.files[runcBin]; exists {
			v := strings.TrimPrefix(content, "runc ")
			return ok("runc version " + v + "\ncommit: v" + v + "-0-g1a2b3c4\nspec: 1.2.1\n")
		}
		return remote.Output{ExitCode: 127}
	case strings.HasPrefix(c, "systemctl is-enabled "):
		state := m.services[strings.TrimPrefix(c, "systemctl is-enabled ")]
		return remote.Output{Stdout: []byte(state + "\n"), ExitCode: map[bool]int{true: 0, false: 1}[state == "enabled"]}
	case strings.HasPrefix(c, "systemctl is-active --quiet "):
		return when(m.active[strings.TrimPrefix(c, "systemctl is-active --quiet ")])
	case c == containerdBin+" config default":
		if _, exists := m.files[containerdBin]; !exists {
			return remote.Output{ExitCode: 127}
		}
		return ok(defaultContainerdConfig)
	case strings.HasPrefix(c, "/usr/local/bin/ctr plugins ls"):
		if m.active["containerd"] && !m.noCRI && !strings.Contains(m.files[containerdConfig], `disabled_plugins = ["cri"]`) {
			return ok("ok\n")
		}
		return ok("")
	case c == containerdBin+" config dump":
		return ok(m.files[containerdConfig])
	case c == "test -S /var/run/crio/crio.sock":
		return when(m.active["crio"])
	case c == "apt-mark showhold":
		var out strings.Builder
		for _, name := range slices.Sorted(maps.Keys(m.held)) {
			out.WriteString(name + "\n")
		}
		return ok(out.String())
	case simulateRe.MatchString(c):
		var out strings.Builder
		for _, name := range m.purged(strings.Fields(simulateRe.FindStringSubmatch(c)[1])) {
			fmt.Fprintf(&out, "Purg %s [%s]\n", name, m.installed[name])
		}
		return ok(out.String())
	case accountRe.MatchString(c):
		user := accountRe.FindStringSubmatch(c)[1]
		if home, found := homes[user]; found {
			return ok(home + "\n" + user + "\n")
		}
		return failed
	case cmpRe.MatchString(c):
		copied, exists := m.files[unquote(cmpRe.FindStringSubmatch(c)[1])]
		return when(exists && copied == m.files[adminConf])
	case sameRe.MatchString(c):
		copied, exists := m.files[unquote(sameRe.FindStringSubmatch(c)[2])]
		rest := func(content string) string { return certificateData.ReplaceAllString(content, "") }
		return when(exists && rest(copied) == rest(m.files[adminConf]))
	case strings.HasPrefix(c, "test -e "):
		_, exists := m.files[unquote(strings.TrimPrefix(c, "test -e "))]
		return when(exists)
	case strings.HasPrefix(c, "sysctl -e "):
		var out strings.Builder
		for _, key := range strings.Fields(strings.TrimPrefix(c, "sysctl -e ")) {
			if value, ok := m.sysctl[key]; ok {
				fmt.Fprintf(&out, "%s = %s\n", key, value)
			}
		}
		return ok(out.String())
	case crictlRe.MatchString(c):
		if sub := crictlRe.FindStringSubmatch(c); m.installed["cri-tools"] == "" || sub[2] != "images -q" {
			return remote.Output{ExitCode: 127}
		}
		return ok(strings.Join(m.images, "\n") + "\n")
	case strings.HasPrefix(c, kubectl+" get node ") && strings.HasSuffix(c, " -o json --ignore-not-found 2>&1"):
		name := unquote(strings.TrimSuffix(strings.TrimPrefix(c, kubectl+" get node "), " -o json --ignore-not-found 2>&1"))
		if _, up := m.files[adminConf]; !up {
			return failed
		}
		if server, there := m.k8sNodes[name]; there {
			return ok(fmt.Sprintf(`{"kind":"Node","metadata":{"name":%q},"status":{"nodeInfo":%s}}`, name, server.nodeInfo()) + "\n")
		}
		return ok("")
	case strings.HasPrefix(c, kubectl+" get --raw "):
		if _, up := m.files[adminConf]; !up || !m.active["kubelet"] {
			return failed
		}
		ready := func(notReady *int) string {
			if *notReady != 0 {
				*notReady--
				return "False"
			}
			return "True"
		}
		conditions := func(ready string) string {
			return `"status":{"conditions":[{"type":"Ready","status":"` + ready + `"}]}`
		}
		switch path := unquote(strings.TrimPrefix(c, kubectl+" get --raw ")); path {
		case "/readyz":
			return ok("ok")
		case "/version", "/version 2>&1":
			// The API server runs the release its kubeadm set it up at
			release, _, _ := strings.Cut(m.installed["kubeadm"], "-")
			return ok(`{"major":"1","minor":"37","gitVersion":"v` + release + `","platform":"linux/amd64"}`)
		case "/api/v1/nodes":
			return ok(`{"kind":"NodeList","items":[` + strings.Repeat(`{},`, max(m.clusterNodes, 1)-1) + `{}]}`)
		case "/api/v1/namespaces/kube-system/pods?labelSelector=tier%3Dcontrol-plane":
			r := ready(&m.notReady)
			var pods []string
			for _, component := range controlPlaneComponents {
				pods = append(pods, fmt.Sprintf(`{"metadata":{"labels":{"component":%q,"tier":"control-plane"}},"spec":{"nodeName":"cp-1"},%s}`, component, conditions(r)))
			}
			return ok(`{"kind":"PodList","items":[` + strings.Join(pods, ",") + `]}`)
		case "/api/v1/nodes/cp-1":
			// NotReady until the Pod network is
			if m.applied == "" {
				return ok("{" + conditions("False") + "}")
			}
			return ok("{" + conditions(ready(&m.networkNotReady)) + "}")
		case "/api/v1/namespaces/kube-system/pods?labelSelector=k8s-app%3Dkube-dns":
			dns := "False"
			if m.applied != "" {
				dns = "True"
			}
			pods := m.dns
			if m.dnsLate {
				pods, m.dnsLate = pods[:len(pods)-1], false
			}
			var items []string
			for _, p := range pods {
				name, node, _ := strings.Cut(p, "@")
				items = append(items, fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"nodeName":%q},%s}`, name, node, conditions(dns)))
			}
			// One stopping, which doesn't count
			items = append(items, `{"metadata":{"name":"coredns-old","deletionTimestamp":"2026-12-06T15:45:50Z"},"spec":{"nodeName":"cp-1"},`+conditions("False")+`}`)
			return ok(`{"items":[` + strings.Join(items, ",") + `]}`)
		}
		return remote.Output{ExitCode: 1, Stdout: []byte("not found: " + c)}
	case c == `kubeadm token list -o jsonpath='{.token}{"\n"}'`:
		var out strings.Builder
		for _, id := range m.tokens {
			out.WriteString(id + ".0123456789abcdef\n")
		}
		return ok(out.String())
	case c == "kubeadm token create --ttl 1h --description 'Velrod joins the workers with it' --print-join-command":
		if _, up := m.files[adminConf]; !up {
			return failed
		}
		m.tokens = append(m.tokens, "abcdef")
		return ok(fakeJoinCommand)
	case strings.HasPrefix(c, "kubectl --kubeconfig "+kubeletConf+" --cache-dir /dev/null --request-timeout 10s get --raw "):
		if m.joinConfig == "" || !m.active["kubelet"] {
			return failed
		}
		if m.tainted != 0 {
			m.tainted--
			return ok(`{"spec":{"taints":[{"key":"node.cilium.io/agent-not-ready","effect":"NoSchedule"},{"key":"example.com/prefer","effect":"PreferNoSchedule"}]},` +
				`"status":{"conditions":[{"type":"Ready","status":"True"}]}}`)
		}
		return ok(`{"status":{"conditions":[{"type":"Ready","status":"True"}],"nodeInfo":` + m.nodeInfo() + `}}`)
	case c == nodes.IdentityCommand:
		return ok(m.machineID + "\n" + m.systemUUID + "\n")
	case c == "ip -4 rule", c == "ip -6 rule":
		return ok(strings.Join(m.ipRules[strings.Fields(c)[1]], "\n") + "\n")
	case helmRe.MatchString(c):
		sub := helmRe.FindStringSubmatch(c)
		if m.files[sub[1]+"/linux-amd64/helm"] == "" || sub[2] != "1.20.5" {
			return failed
		}
		m.helmValues = sub[4]
		return ok(fakeCiliumManifest)
	case strings.HasPrefix(c, "tail -n 1 ") && strings.HasSuffix(c, "/helm.log'"):
		return ok("Error: chart \"cilium\" version \"9.9.9\" not found in https://helm.cilium.io repository\n")
	case c == "ls /sys/devices/virtual/net":
		return ok(strings.Join(m.links, "\n") + "\n")
	case c == "find "+cniConfigs+" "+cniPlugins+" -mindepth 1 -maxdepth 1 2>/dev/null":
		var out strings.Builder
		for _, dir := range []string{cniConfigs, cniPlugins} {
			for _, p := range m.under(dir) {
				out.WriteString(p + "\n")
			}
		}
		return ok(out.String())
	case c == "kubelet --version", c == "kubeadm version -o short", c == "kubectl version --client":
		name := strings.Fields(c)[0]
		version, installed := m.installed[name]
		if !installed {
			return remote.Output{ExitCode: 127}
		}
		v := "v" + strings.Split(version, "-")[0]
		return ok(map[string]string{"kubelet": "Kubernetes " + v, "kubeadm": v, "kubectl": "Client Version: " + v + "\nKustomize Version: v5.7.1"}[name] + "\n")
	}
	return remote.Output{ExitCode: 127, Stdout: []byte("unknown read: " + c)}
}

func (m *fakeNode) change(c, stdin string) remote.Output {
	if args, ok := strings.CutPrefix(c, apt.Get+" "); ok {
		verb, names, _ := strings.Cut(args, " ")
		switch verb {
		case "update":
		case "remove":
			for _, name := range strings.Fields(names) {
				delete(m.installed, name)
				// A package's service stops as it goes
				if name == "containerd" || name == "containerd.io" {
					m.active["containerd"] = false
				}
			}
		case "purge":
			purged := m.purged(strings.Fields(names))
			for _, name := range purged {
				delete(m.installed, name)
				if service, ok := packageServices[name]; ok {
					delete(m.services, service)
					delete(m.active, service)
				}
			}
			// dpkg removes their directories, deepest first, once they're empty and no other package ships them
			var dirs []string
			for _, name := range purged {
				dirs = append(dirs, m.repo[name].dirs...)
			}
			slices.SortFunc(dirs, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })
			for _, d := range dirs {
				shipped := slices.ContainsFunc(slices.Collect(maps.Keys(m.installed)), func(name string) bool { return slices.Contains(m.repo[name].dirs, d) })
				if !shipped && len(m.under(d)) == 0 {
					delete(m.dirs, d)
					delete(m.birth, d)
				}
			}
		case "install":
			for _, name := range strings.Fields(names) {
				if strings.HasPrefix(name, "--") {
					continue
				}
				// A version asked for is the one installed, as an older one still in the repository would be
				name, version, pinned := strings.Cut(name, "=")
				if !m.install(name) {
					return remote.Output{Stdout: []byte("E: Unable to locate package " + name + "\n"), ExitCode: 100}
				}
				if pinned {
					m.installed[name] = version
				}
			}
		}
		return remote.Output{Stdout: []byte("Reading package lists...\n")}
	}
	sum := func(dir, file, line string) remote.Output {
		want, name, _ := strings.Cut(strings.TrimSpace(line), "  ")
		if name != file || fmt.Sprintf("%x", sha256.Sum256([]byte(m.files[dir+"/"+file]))) != want {
			return remote.Output{Stdout: []byte(file + ": FAILED\nsha256sum: WARNING: 1 computed checksum did NOT match\n"), ExitCode: 1}
		}
		return remote.Output{Stdout: []byte(file + ": OK\n")}
	}
	switch {
	case giveRe.MatchString(c):
		sub := giveRe.FindStringSubmatch(c)
		if sub[3] != "" {
			m.dirs[unquote(sub[3])] = true
			m.owners[unquote(sub[3])] = sub[1] + ":" + sub[2]
		}
		m.files[unquote(sub[6])] = m.files[adminConf]
		m.owners[unquote(sub[6])] = sub[4] + ":" + sub[5]
	case strings.HasPrefix(c, "install -d "), c == "systemctl daemon-reload":
		// install -d -m <mode> <dirs>
		if args, ok := strings.CutPrefix(c, "install -d "); ok {
			for _, d := range strings.Fields(args)[2:] {
				m.dirs[unquote(d)] = true
			}
		}
		// systemd sees a unit file that's new as a service that's off. Reloaded, it forgets one whose file is gone,
		// unless a link left behind still turns it on at boot, as removing Docker's containerd.io leaves one
		_, unit := m.files[containerdUnit]
		_, packaged := m.installed["containerd.io"]
		switch {
		case unit && m.services["containerd"] == "":
			m.services["containerd"] = "disabled"
		case c == "systemctl daemon-reload" && !unit && !packaged && m.services["containerd"] != "enabled":
			delete(m.services, "containerd")
		}
	case c == "apt-mark unhold" || strings.HasPrefix(c, "apt-mark unhold "):
		for _, name := range strings.Fields(strings.TrimPrefix(c, "apt-mark unhold ")) {
			delete(m.held, name)
		}
	case strings.HasPrefix(c, "rm -f "):
		for _, f := range strings.Fields(strings.TrimPrefix(c, "rm -f ")) {
			delete(m.files, unquote(f))
		}
	case mvRe.MatchString(c):
		sub := mvRe.FindStringSubmatch(c)
		m.files[unquote(sub[2])] = m.files[unquote(sub[1])]
		delete(m.files, unquote(sub[1]))
	case restoreRe.MatchString(c):
		sub := restoreRe.FindStringSubmatch(c)
		for _, f := range strings.Fields(sub[1]) {
			f = unquote(f)
			if kept, exists := m.files[f+sub[2]]; exists {
				m.files[f] = kept
				delete(m.files, f+sub[2])
			} else {
				delete(m.files, f)
			}
		}
	case strings.HasPrefix(c, "systemctl disable --now "):
		name := strings.TrimPrefix(c, "systemctl disable --now ")
		m.services[name], m.active[name] = "disabled", false
	case strings.HasPrefix(c, "systemctl stop "):
		service := strings.TrimPrefix(c, "systemctl stop ")
		m.active[service] = false
		// CRI-O says it shut down cleanly
		if service == "crio" {
			m.files["/var/lib/crio/clean.shutdown"] = ""
		}
	case downloadRe.MatchString(c):
		sub := downloadRe.FindStringSubmatch(c)
		body, found := m.urls[sub[2]]
		if !found {
			return remote.Output{Stdout: []byte("curl: (22) The requested URL returned error: 404\n"), ExitCode: 22}
		}
		m.files[sub[1]] = body
	case sumRe.MatchString(c):
		sub := sumRe.FindStringSubmatch(c)
		return sum(sub[1], strings.TrimSuffix(sub[2], ".sha256sum"), m.files[sub[1]+"/"+sub[2]])
	case runcSumRe.MatchString(c):
		sub := runcSumRe.FindStringSubmatch(c)
		for line := range strings.SplitSeq(m.files[sub[1]+"/runc.sha256sum"], "\n") {
			if strings.HasSuffix(line, " "+sub[2]) {
				return sum(sub[1], sub[2], line)
			}
		}
		return remote.Output{Stdout: []byte("sha256sum: 'standard input': no properly formatted checksum lines found\n"), ExitCode: 1}
	case extractRe.MatchString(c):
		archive := m.files[extractRe.FindStringSubmatch(c)[1]]
		for _, f := range containerdFiles {
			m.files[f] = archive
		}
		return remote.Output{Stdout: []byte("bin/\nbin/containerd\nbin/containerd-shim-runc-v2\nbin/ctr\nbin/containerd-stress\n")}
	case installRe.MatchString(c):
		sub := installRe.FindStringSubmatch(c)
		m.files[sub[2]] = m.files[sub[1]]
	case cacheRe.MatchString(c):
		dir := cacheRe.FindStringSubmatch(c)[1]
		for p := range m.files {
			if strings.HasPrefix(p, dir+"/cache/") {
				delete(m.files, p)
			}
		}
		if m.dirs[dir] && len(m.under(dir)) == 0 {
			delete(m.dirs, dir)
		}
	case strings.HasPrefix(c, "rm -rf "):
		for _, dir := range strings.Fields(strings.TrimPrefix(c, "rm -rf ")) {
			dir = unquote(dir)
			for f := range m.files {
				if f == dir || strings.HasPrefix(f, dir+"/") {
					delete(m.files, f)
				}
			}
			for d := range m.dirs {
				if d == dir || strings.HasPrefix(d, dir+"/") {
					delete(m.dirs, d)
				}
			}
		}
	case markRe.MatchString(c):
		for _, f := range strings.Fields(markRe.FindStringSubmatch(c)[1]) {
			if f = unquote(f); m.isDir(path.Dir(f)) {
				m.files[f] = ""
			}
		}
	case strings.HasPrefix(c, "rmdir "):
		dir := unquote(strings.TrimPrefix(c, "rmdir "))
		if len(m.under(dir)) > 0 {
			return remote.Output{Stdout: []byte("rmdir: failed to remove '" + dir + "': Directory not empty\n"), ExitCode: 1}
		}
		delete(m.dirs, dir)
	case c == "kubeadm config images pull --config /dev/stdin":
		for _, image := range controlPlaneImages {
			if !slices.Contains(m.images, image) {
				m.images = append(m.images, image)
			}
		}
	case c == "kubeadm join --config /dev/stdin":
		if _, there := m.files[kubeletConf]; there {
			return remote.Output{Stdout: []byte("[ERROR FileAvailable--etc-kubernetes-kubelet.conf]: /etc/kubernetes/kubelet.conf already exists\n"), ExitCode: 1}
		}
		// The kubelet starts with the cluster's credentials, and kube-proxy with its rules and settings
		m.joinConfig = stdin
		m.files[kubeletConf], m.files["/etc/kubernetes/pki/ca.crt"], m.files["/var/lib/kubelet/config.yaml"] = "kubeadm", "kubeadm", "kubeadm"
		m.dirs["/var/log/pods"], m.dirs["/var/lib/cni"] = true, true
		m.runContainers()
		m.active["kubelet"], m.active["kubepods.slice"] = true, true
		m.sysctl["kernel.panic"], m.sysctl["vm.overcommit_memory"], m.sysctl["net.ipv4.conf.all.route_localnet"] = "10", "1", "1"
		m.rules = append(m.rules, ":KUBE-SERVICES - [0:0]")
		m.images = append(m.images, "sha256:proxy", "sha256:pause")
		m.links = append(m.links, "flannel.1")
		return remote.Output{Stdout: []byte("This node has joined the cluster:\n")}
	case strings.HasPrefix(c, "kubeadm token delete "):
		ids := strings.Fields(strings.TrimPrefix(c, "kubeadm token delete "))
		m.tokens = slices.DeleteFunc(m.tokens, func(t string) bool { return slices.Contains(ids, t) })
	case strings.HasPrefix(c, kubectl+" -n kube-system delete pod ") && strings.HasSuffix(c, " --wait=false"):
		name := unquote(strings.TrimSuffix(strings.TrimPrefix(c, kubectl+" -n kube-system delete pod "), " --wait=false"))
		i := slices.IndexFunc(m.dns, func(p string) bool { return strings.HasPrefix(p, name+"@") })
		if i < 0 {
			return remote.Output{Stdout: []byte("Error from server (NotFound): pods \"" + name + "\" not found\n"), ExitCode: 1}
		}
		to := "worker-1"
		if len(m.dnsTo) > 0 {
			to, m.dnsTo = m.dnsTo[0], m.dnsTo[1:]
		}
		m.dns = append(slices.Delete(m.dns, i, i+1), fmt.Sprintf("coredns-%d@%s", len(m.changed), to))
		m.dnsLate = true
	case c == "kubeadm init --config /dev/stdin --skip-token-print":
		if _, there := m.files[adminConf]; there {
			return remote.Output{Stdout: []byte("[ERROR FileAvailable--etc-kubernetes-admin.conf]: /etc/kubernetes/admin.conf already exists\n"), ExitCode: 1}
		}
		m.kubeadmConfig = stdin
		// It makes a join token of its own, good for a day
		m.tokens = append(m.tokens, "initok")
		for _, f := range kubeadmFiles {
			m.files[f] = "kubeadm"
		}
		for _, dir := range controlPlanePaths[:6] {
			m.files[dir] = "directory"
		}
		m.runContainers()
		m.active["kubelet"], m.active["kubepods.slice"] = true, true
		for key, value := range map[string]string{"kernel.panic": "10", "kernel.panic_on_oops": "1", "vm.overcommit_memory": "1", "net.ipv4.conf.all.route_localnet": "1"} {
			m.sysctl[key] = value
		}
		m.rules = append(m.rules, ":KUBE-SERVICES - [0:0]", "-A OUTPUT -m comment --comment \"kubernetes service portals\" -j KUBE-SERVICES", "-A KUBE-FIREWALL -j DROP")
		return remote.Output{Stdout: []byte("Your Kubernetes control-plane has initialized successfully!\n\nkubeadm join 10.0.0.1:6443 --token <value withheld> \\\n")}
	case resetRe.MatchString(c):
		// It removes its files and empties the directories, which stay; the Pods go, with their ends of the network
		for _, f := range kubeadmFiles {
			delete(m.files, f)
		}
		m.active["kubelet"] = false
		m.links = slices.DeleteFunc(m.links, func(l string) bool { return strings.HasPrefix(l, "veth") || strings.HasPrefix(l, "lxc") })
		m.observer = false
	case c == kube.Apply && stdin == kube.Observer.Manifest:
		m.observer = true
	case c == kubectl+" apply -f -" && stdin == fakeCiliumManifest:
		// Cilium's DaemonSet sets other CNI configs aside, puts its own and its plugin on the node, moves the local
		// table's rule, mounts cgroup2 and pins its programs, and changes kernel settings, one for good
		m.applied = stdin
		for _, f := range m.under(cniConfigs) {
			if strings.HasSuffix(f, ".conflist") {
				m.files[f+".cilium_bak"] = m.files[f]
				delete(m.files, f)
			}
		}
		m.files[cniConfigs+"/05-cilium.conflist"], m.files[cniPlugins+"/cilium-cni"] = "cilium's", "cilium-cni"
		m.files["/etc/sysctl.d/99-zzz-override_cilium.conf"] = "net.ipv4.conf.all.rp_filter = 0\n"
		for _, d := range []string{"/var/lib/cni", "/run/netns", "/run/cilium", "/run/cilium/cgroupv2", "/sys/fs/bpf/cilium", "/sys/fs/bpf/tc", "/sys/fs/bpf/tc/globals"} {
			m.dirs[d] = true
		}
		m.mounts = append(m.mounts, "622 26 0:27 / /run/cilium/cgroupv2 rw,relatime shared:9 - cgroup2 none rw")
		m.links = append(m.links, "cilium_net", "cilium_host", "cilium_vxlan", "lxc1a2b3c4d")
		m.ipRules["-4"] = []string{"9:\tfrom all fwmark 0x200/0xf00 lookup 2004", "100:\tfrom all lookup local", "32766:\tfrom all lookup main", "32767:\tfrom all lookup default"}
		m.rules = append(m.rules, ":CILIUM_INPUT - [0:0]", "-A INPUT -m comment --comment \"cilium-feeder: CILIUM_INPUT\" -j CILIUM_INPUT")
		m.sysctl["kernel.timer_migration"], m.sysctl["kernel.unprivileged_bpf_disabled"] = "0", "1"
		m.oneWay["kernel.unprivileged_bpf_disabled"] = true
		m.images = append(m.images, "sha256:cilium", "sha256:cilium-operator", "sha256:cilium-envoy")
	case c == kubectl+" apply -f -":
		// Flannel's DaemonSet puts its CNI config and plugin on the node, and its links, rules and state
		m.applied = stdin
		m.files[cniConfigs+"/10-flannel.conflist"], m.files[cniPlugins+"/flannel"] = "flannel's", "flannel"
		m.dirs["/var/lib/cni"], m.dirs["/run/flannel"], m.dirs["/run/netns"] = true, true, true
		m.files["/run/flannel/subnet.env"] = "FLANNEL_NETWORK=10.244.0.0/16\n"
		m.links = append(m.links, "flannel.1", "cni0", "veth91db92b3", "veth1e225f63")
		m.rules = append(m.rules, ":FLANNEL-FWD - [0:0]", "-A FORWARD -m comment --comment \"flanneld forward\" -j FLANNEL-FWD")
		m.images = append(m.images, "sha256:flannel", "sha256:flannel-cni-plugin")
	case strings.HasPrefix(c, kubectl+" drain "):
		// Its Pods leave it; the Node stays, cordoned
	case strings.HasPrefix(c, kubectl+" delete node ") && strings.HasSuffix(c, " --ignore-not-found"):
		delete(m.k8sNodes, unquote(strings.TrimSuffix(strings.TrimPrefix(c, kubectl+" delete node "), " --ignore-not-found")))
	case c == kubectl+" delete --ignore-not-found --wait=false -f -":
		if stdin == m.applied {
			m.applied = ""
		}
	case strings.HasPrefix(c, "for l in "):
		for _, l := range strings.Fields(strings.TrimSuffix(strings.TrimPrefix(c, "for l in "), `; do if [ -e "/sys/class/net/$l" ]; then ip link delete "$l"; fi; done`)) {
			m.links = slices.DeleteFunc(m.links, func(have string) bool { return have == unquote(l) })
		}
	case strings.HasPrefix(c, "for t in iptables ip6tables; do "):
		m.rules = slices.DeleteFunc(m.rules, func(r string) bool {
			return strings.Contains(r, "KUBE-") || strings.Contains(r, "FLANNEL-") || strings.Contains(r, "CNI-") || strings.Contains(r, "CILIUM_")
		})
	case strings.HasPrefix(c, "for s in "):
		// One by one, as the kernel won't put some back
		for _, setting := range strings.Fields(strings.TrimSuffix(strings.TrimPrefix(c, "for s in "), `; do sysctl -q -e -w "$s" || true; done`)) {
			key, value, _ := strings.Cut(unquote(setting), "=")
			if !m.oneWay[key] {
				m.sysctl[key] = value
			}
		}
	case ruleRe.MatchString(c):
		sub := ruleRe.FindStringSubmatch(c)
		rule := sub[3] + ":\t" + sub[4]
		if sub[2] == "add" {
			m.ipRules[sub[1]] = append(m.ipRules[sub[1]], rule)
			slices.SortStableFunc(m.ipRules[sub[1]], func(a, b string) int {
				pa, _ := strconv.Atoi(strings.Split(a, ":")[0])
				pb, _ := strconv.Atoi(strings.Split(b, ":")[0])
				return pa - pb
			})
		} else {
			m.ipRules[sub[1]] = slices.DeleteFunc(m.ipRules[sub[1]], func(r string) bool { return r == rule })
		}
	case strings.HasPrefix(c, "ip -4 route flush table "), strings.HasPrefix(c, "ip -6 route flush table "):
	case strings.HasPrefix(c, "umount "):
		for _, target := range strings.Fields(strings.TrimPrefix(c, "umount ")) {
			m.mounts = slices.DeleteFunc(m.mounts, func(line string) bool { return strings.Fields(line)[4] == unquote(target) })
		}
	case strings.HasPrefix(c, "tar -xzf ") && strings.HasSuffix(c, " linux-amd64/helm"):
		fields := strings.Fields(c)
		m.files[unquote(fields[4])+"/linux-amd64/helm"] = m.files[unquote(fields[2])]
	case crictlRe.MatchString(c) && strings.HasPrefix(crictlRe.FindStringSubmatch(c)[2], "rmi "):
		for _, id := range strings.Fields(strings.TrimPrefix(crictlRe.FindStringSubmatch(c)[2], "rmi ")) {
			m.images = slices.DeleteFunc(m.images, func(image string) bool { return image == id })
		}
	case cpRe.MatchString(c):
		sub := cpRe.FindStringSubmatch(c)
		m.files[unquote(sub[2])] = m.files[unquote(sub[1])]
	case writeRe.MatchString(c):
		m.files[unquote(writeRe.FindStringSubmatch(c)[1])] = stdin
	case strings.HasPrefix(c, "systemctl enable "):
		m.services[strings.TrimPrefix(c, "systemctl enable ")] = "enabled"
	case strings.HasPrefix(c, "systemctl restart "), strings.HasPrefix(c, "systemctl start "):
		m.start(c[strings.LastIndex(c, " ")+1:])
	case strings.HasPrefix(c, "apt-mark hold "):
		for _, name := range strings.Fields(strings.TrimPrefix(c, "apt-mark hold ")) {
			m.held[name] = true
		}
	default:
		return remote.Output{ExitCode: 127, Stdout: []byte("unknown change: " + c)}
	}
	return remote.Output{}
}

// install installs a package and what it needs, as its package scripts would, or reports that no repository has it
func (m *fakeNode) install(name string) bool {
	p, found := m.repo[name]
	if !found || p.needs != "" && m.files[p.needs] == "" {
		return false
	}
	// Already at that version, apt leaves it, and its package scripts don't run
	if m.installed[name] == p.version {
		return true
	}
	m.installed[name] = p.version
	for _, d := range p.dirs {
		if !m.isDir(d) {
			m.dirs[d], m.birth[d] = true, m.clock
		}
	}
	for _, dep := range p.deps {
		m.install(dep)
	}
	switch name {
	case "cri-o":
		m.services["crio"] = "disabled"
	case "kubelet":
		// pkgs.k8s.io's package turns it on at boot, and leaves it stopped
		m.services["kubelet"] = "enabled"
	case "containerd.io":
		m.services["containerd"] = "enabled"
		m.start("containerd")
	}
	return true
}

// runContainers is what running the first containers makes: with CRI-O, crun's BPF pins.
func (m *fakeNode) runContainers() {
	if m.active["crio"] {
		m.dirs["/sys/fs/bpf/crun"] = true
	}
}

// start starts a service; a runtime makes the directories it keeps its data in, unless they're there
func (m *fakeNode) start(service string) {
	m.active[service] = true
	if service == "crio" && !m.dirs["/var/lib/containers"] {
		for _, d := range []string{"/var/lib/containers", "/var/lib/containers/storage", "/run/containers", "/run/containers/storage", "/run/crio",
			"/var/log/crio", "/var/log/crio/pods", "/usr/share/containers", "/usr/share/containers/oci", "/usr/share/containers/oci/hooks.d",
			"/opt/cni", "/opt/cni/bin", "/etc/crio/auth", "/etc/crio/policies", "/run/netns"} {
			m.dirs[d] = true
		}
		m.files["/var/lib/crio/clean.shutdown.supported"] = ""
	}
	if service == "containerd" && !m.dirs["/var/lib/containerd"] {
		for _, d := range []string{"/var/lib/containerd", "/var/lib/containerd/io.containerd.metadata.v1.bolt", "/run/containerd", "/opt/containerd",
			"/opt/containerd/bin", "/opt/containerd/lib", "/etc/cni", "/etc/cni/net.d"} {
			if !m.isDir(d) {
				m.dirs[d] = true
			}
		}
		m.files["/var/lib/containerd/io.containerd.metadata.v1.bolt/meta.db"] = "containerd's"
	}
}

// isDir is whether dir is a directory: one made, or one that files are in.
func (m *fakeNode) isDir(dir string) bool {
	return m.dirs[dir] || len(m.under(dir)) > 0
}

// under lists what's in the directory dir, files and directories, sorted.
func (m *fakeNode) under(dir string) []string {
	var found []string
	for _, p := range slices.Concat(slices.Collect(maps.Keys(m.files)), slices.Collect(maps.Keys(m.dirs))) {
		if rest, ok := strings.CutPrefix(p, dir+"/"); ok {
			child, _, _ := strings.Cut(rest, "/")
			if !slices.Contains(found, dir+"/"+child) {
				found = append(found, dir+"/"+child)
			}
		}
	}
	slices.Sort(found)
	return found
}

// purged is what purging names takes with it: those installed, and whatever installed needs one of them, as apt says.
func (m *fakeNode) purged(names []string) []string {
	gone := map[string]bool{}
	for _, name := range names {
		if _, ok := m.installed[name]; ok {
			gone[name] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for name := range m.installed {
			if !gone[name] && slices.ContainsFunc(m.repo[name].deps, func(dep string) bool { return gone[dep] }) {
				gone[name], changed = true, true
			}
		}
	}
	return slices.Sorted(maps.Keys(gone))
}

func runStageOn(t *testing.T, m *fakeNode, runtime clusters.Runtime) ([]Change, error, []string) {
	t.Helper()
	var log []string
	s := &stageChanges{node: &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}, suffix: ".velrod-01a24117"}
	err := s.installRuntime(t.Context(), clusters.Cluster{ContainerRuntime: runtime, KubernetesVersion: "1.37"})
	return s.changes, err, log
}

func containerdRelease(version, previous string) Change {
	return Change{Kind: ChangeRelease, Name: "containerd", Value: version, Previous: previous, Files: containerdFiles}
}

func runcRelease(version string) Change {
	return Change{Kind: ChangeRelease, Name: "runc", Value: version, Files: []string{runcBin}}
}

func TestInstallContainerd(t *testing.T) {
	m := newFakeNode()
	changes, err, log := runStageOn(t, m, clusters.RuntimeContainerd)
	if err != nil {
		t.Fatalf("installRuntime: %v\n%s", err, strings.Join(log, "\n"))
	}
	want := []Change{
		// The distribution's runc would sit beside the one from its project's release
		{Kind: ChangePackageRemoved, Name: "runc", Previous: "1.1.15+ds1-2"},
		containerdRelease("2.4.3", ""),
		runcRelease("1.6.0"),
		// The directories for its unit and config, and those it makes for its data as it first starts
		{Kind: ChangeDirectory, Path: "/usr/local/lib/systemd"},
		{Kind: ChangeDirectory, Path: "/usr/local/lib/systemd/system"},
		{Kind: ChangeDirectory, Path: "/etc/containerd"},
		{Kind: ChangeFile, Path: containerdUnit},
		{Kind: ChangeFile, Path: containerdConfig},
		{Kind: ChangeService, Name: "containerd", Previous: "disabled"},
		{Kind: ChangeRuntimeData, Name: "containerd", Files: containerdData},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v\nwant %+v", changes, want)
	}
	if m.files[containerdBin] != "containerd 2.4.3" || m.files[runcBin] != "runc 1.6.0" || m.files[containerdUnit] != fakeContainerdUnit {
		t.Errorf("containerd %q, runc %q, unit %q", m.files[containerdBin], m.files[runcBin], m.files[containerdUnit])
	}
	if got := m.files[containerdConfig]; got != strings.Replace(defaultContainerdConfig, "SystemdCgroup = false", "SystemdCgroup = true", 1) {
		t.Errorf("config = %q", got)
	}
	if !m.active["containerd"] || !slices.Contains(m.changed, "systemctl daemon-reload") {
		t.Errorf("containerd active %v, ran %q", m.active["containerd"], m.changed)
	}
	// The downloads are checked against their sums, then removed
	for _, line := range []string{"info   containerd-2.4.3-linux-amd64.tar.gz: OK", "info   runc.amd64: OK", "info Installing containerd 2.4.3, its latest release."} {
		if !slices.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, strings.Join(log, "\n"))
		}
	}
	for f := range m.files {
		if strings.HasPrefix(f, "/var/tmp/") {
			t.Errorf("%s is left behind", f)
		}
	}

	// Again, on the node as it's left: nothing to download or change, and no restart
	m.changed = nil
	changes, err, log = runStageOn(t, m, clusters.RuntimeContainerd)
	if err != nil || len(changes) != 0 || slices.ContainsFunc(m.changed, func(c string) bool {
		return strings.HasPrefix(c, "curl") || c == "systemctl restart containerd"
	}) {
		t.Errorf("second run: changes %+v, err %v, ran %q", changes, err, m.changed)
	}
	if !slices.Contains(log, "info containerd 2.4.3, its latest release, is installed already.") {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
}

func TestInstallContainerdUpgradesToANewRelease(t *testing.T) {
	m := newFakeNode()
	if _, err, _ := runStageOn(t, m, clusters.RuntimeContainerd); err != nil {
		t.Fatal(err)
	}
	m.urls["https://github.com/containerd/containerd/releases/latest"] = "https://github.com/containerd/containerd/releases/tag/v2.4.4"
	m.changed = nil
	changes, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
	// The binaries it replaces are kept, for undoing; runc, at its latest already, stays
	upgrade := containerdRelease("2.4.4", "2.4.3")
	upgrade.Backup = ".velrod-01a24117"
	if err != nil || !reflect.DeepEqual(changes, []Change{upgrade}) {
		t.Errorf("changes = %+v, %v; want %+v", changes, err, upgrade)
	}
	if m.files[containerdBin] != "containerd 2.4.4" || m.files[containerdBin+".velrod-01a24117"] != "containerd 2.4.3" || !slices.Contains(m.changed, "systemctl restart containerd") {
		t.Errorf("containerd %q, kept %q, ran %q", m.files[containerdBin], m.files[containerdBin+".velrod-01a24117"], m.changed)
	}
}

func TestInstallContainerdReplacesDockersPackage(t *testing.T) {
	m := newFakeNode()
	delete(m.installed, "runc")
	// Docker's containerd, without Docker Engine, and the config its package left, with the CRI service off
	m.installed["containerd.io"] = "2.4.2-4~debian.13~trixie"
	m.files[containerdConfig] = `disabled_plugins = ["cri"]` + "\n"
	m.services["containerd"] = "enabled"
	m.start("containerd")
	changes, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
	// Its config's directory and its data are there already, and stay
	want := []Change{
		{Kind: ChangePackageRemoved, Name: "containerd.io", Previous: "2.4.2-4~debian.13~trixie"},
		containerdRelease("2.4.3", ""),
		runcRelease("1.6.0"),
		{Kind: ChangeDirectory, Path: "/usr/local/lib/systemd"},
		{Kind: ChangeDirectory, Path: "/usr/local/lib/systemd/system"},
		{Kind: ChangeFile, Path: containerdUnit},
		{Kind: ChangeFile, Path: containerdConfig, Backup: containerdConfig + ".velrod-01a24117"},
	}
	if err != nil || !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v, %v\nwant %+v", changes, err, want)
	}
}

func TestInstallContainerdLeavesDockerEngine(t *testing.T) {
	m := newFakeNode()
	m.installed["docker-ce"], m.installed["containerd.io"] = "5:29.1.2-1~debian.13~trixie", "2.4.2-4~debian.13~trixie"
	changes, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
	if err == nil || !strings.Contains(err.Error(), "docker-ce is installed, and removing its containerd would remove Docker with it") || len(changes) != 0 || len(m.changed) != 0 {
		t.Errorf("changes = %+v, err = %v, ran %q", changes, err, m.changed)
	}
}

func TestInstallCRIO(t *testing.T) {
	m := newFakeNode()
	changes, err, log := runStageOn(t, m, clusters.RuntimeCRIO)
	if err != nil {
		t.Fatalf("installRuntime: %v\n%s", err, strings.Join(log, "\n"))
	}
	want := []Change{
		{Kind: ChangeFile, Path: crioKey},
		{Kind: ChangeFile, Path: crioSources},
		// What it needs comes with it, and counts, for undoing
		{Kind: ChangePackage, Name: "conntrack", Value: "1:1.4.8-2"},
		{Kind: ChangePackage, Name: "cri-o", Value: "1.37.0-1.1"},
		{Kind: ChangeService, Name: "crio", Previous: "disabled"},
		// And what it makes as it first starts
		{Kind: ChangeRuntimeData, Name: "crio", Files: crioData},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v\nwant %+v", changes, want)
	}
	if got := m.files[crioSources]; got != "deb [signed-by=/etc/apt/keyrings/cri-o-apt-keyring.asc] https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v1.37/deb/ /\n" {
		t.Errorf("sources = %q", got)
	}
	// The distribution's runc stays: CRI-O doesn't conflict with it
	if m.installed["runc"] == "" || !m.active["crio"] {
		t.Errorf("runc %q, crio active %v", m.installed["runc"], m.active["crio"])
	}
}

func TestInstallRuntimeInstallsCurlFirst(t *testing.T) {
	m := newFakeNode()
	delete(m.installed, "curl")
	changes, err, _ := runStageOn(t, m, clusters.RuntimeCRIO)
	want := []Change{{Kind: ChangePackage, Name: "curl", Value: "8.14.1-2"}, {Kind: ChangePackage, Name: "libcurl4t64", Value: "8.14.1-2"}}
	if err != nil || len(changes) < 2 || !reflect.DeepEqual(changes[:2], want) {
		t.Errorf("changes = %+v, %v", changes, err)
	}
}

func TestInstallRuntimeFailures(t *testing.T) {
	t.Run("a download that doesn't match its sum", func(t *testing.T) {
		m := newFakeNode()
		m.urls["https://github.com/containerd/containerd/releases/download/v2.4.3/containerd-2.4.3-linux-amd64.tar.gz"] = "tampered"
		changes, err, log := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || !strings.Contains(err.Error(), "exited with status 1: sha256sum: WARNING: 1 computed checksum did NOT match") {
			t.Errorf("err = %v", err)
		}
		// Nothing of it is installed, and the download is removed
		if len(changes) != 1 || m.files[containerdBin] != "" || m.files["/var/tmp/velrod-01a24117/containerd-2.4.3-linux-amd64.tar.gz"] != "" {
			t.Errorf("changes = %+v, files %v\n%s", changes, m.files, strings.Join(log, "\n"))
		}
	})
	t.Run("runc's sums without this architecture", func(t *testing.T) {
		m := newFakeNode()
		m.urls["https://github.com/opencontainers/runc/releases/download/v1.6.0/runc.sha256sum"] = "-----BEGIN PGP SIGNED MESSAGE-----\n"
		_, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || !strings.Contains(err.Error(), "no properly formatted checksum lines found") || m.files[runcBin] != "" {
			t.Errorf("err = %v, runc %q", err, m.files[runcBin])
		}
	})
	t.Run("no latest release", func(t *testing.T) {
		m := newFakeNode()
		delete(m.urls, "https://github.com/containerd/containerd/releases/latest")
		_, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || err.Error() != "couldn't find containerd/containerd's latest release on github.com" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a unit that isn't one", func(t *testing.T) {
		m := newFakeNode()
		m.urls["https://raw.githubusercontent.com/containerd/containerd/v2.4.3/containerd.service"] = "<html>blocked</html>"
		_, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || err.Error() != "couldn't download containerd 2.4.3's systemd unit" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("the CRI service stays off", func(t *testing.T) {
		m := newFakeNode()
		m.noCRI = true
		_, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || !strings.Contains(err.Error(), "CRI service isn't running") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("apt fails", func(t *testing.T) {
		m := newFakeNode()
		install := apt.Get + " install cri-o"
		m.fail[install] = "E: Failed to fetch https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v1.37/deb/Packages  404  Not Found\n"
		changes, err, log := runStageOn(t, m, clusters.RuntimeCRIO)
		if err == nil || !strings.Contains(err.Error(), "exited with status 100: E: Failed to fetch") {
			t.Errorf("err = %v", err)
		}
		// What it changed before is kept, for undoing
		if len(changes) != 2 || changes[1].Path != crioSources {
			t.Errorf("changes = %+v", changes)
		}
		if !slices.Contains(log, "info   E: Failed to fetch https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v1.37/deb/Packages  404  Not Found") {
			t.Errorf("apt's output isn't logged:\n%s", strings.Join(log, "\n"))
		}
	})
}

func TestChangeSummaries(t *testing.T) {
	upgrade := containerdRelease("2.4.4", "2.4.3")
	upgrade.Backup = ".velrod-1"
	for _, c := range []struct {
		change Change
		want   string
	}{
		{Change{Kind: ChangeFile, Path: containerdConfig, Backup: containerdConfig + ".velrod-1"}, "Changed /etc/containerd/config.toml, keeping the one before as /etc/containerd/config.toml.velrod-1."},
		{Change{Kind: ChangeFile, Path: containerdUnit}, "Created " + containerdUnit + "."},
		{Change{Kind: ChangePackage, Name: "cri-o", Value: "1.37.0-1.1"}, "Installed cri-o 1.37.0-1.1."},
		{Change{Kind: ChangePackage, Name: "cri-o", Value: "1.37.0-1.1", Previous: "1.36.2-1.1"}, "Upgraded cri-o to 1.37.0-1.1, from 1.36.2-1.1."},
		{Change{Kind: ChangePackageRemoved, Name: "runc", Previous: "1.1.15"}, "Removed runc 1.1.15."},
		{Change{Kind: ChangeService, Name: "crio", Previous: "disabled"}, "Turned crio on at boot."},
		{Change{Kind: ChangePackageHeld, Name: "kubelet", Value: "1.37.3-1.1"}, "Held kubelet at 1.37.3-1.1, so upgrades leave it."},
		{containerdRelease("2.4.3", ""), "Installed containerd 2.4.3 from its release on GitHub, as /usr/local/bin/containerd, containerd-shim-runc-v2, ctr and containerd-stress."},
		{runcRelease("1.6.0"), "Installed runc 1.6.0 from its release on GitHub, as /usr/local/sbin/runc."},
		{upgrade, "Upgraded containerd to 2.4.4, from 2.4.3, from its release on GitHub, as /usr/local/bin/containerd, containerd-shim-runc-v2, ctr and containerd-stress. " +
			"The files it replaced are kept with .velrod-1 after their names."},
		{Change{Kind: ChangeDirectory, Path: "/etc/containerd"}, "Created the directory /etc/containerd."},
		{Change{Kind: ChangeRuntimeData, Name: "containerd", Files: []string{"/var/lib/containerd", "/run/containerd"}},
			"Started containerd for the first time, which made /var/lib/containerd and /run/containerd for its data."},
		{Change{Kind: ChangeControlPlane, Path: containerdSocket, Value: "v1.37.3"}, "Created the cluster's control plane with kubeadm init, at Kubernetes v1.37.3."},
		{Change{Kind: ChangePodNetwork, Name: "Flannel", Value: "0.28.11"}, "Installed Flannel 0.28.11 as the cluster's Pod network."},
		{Change{Kind: ChangeJoin, Name: "10.0.0.1:6443", Value: "v1.37.3"}, "Joined the cluster at 10.0.0.1:6443 with kubeadm join, at Kubernetes v1.37.3."},
		{Change{Kind: ChangeJoin, Name: "10.0.0.1:6443", Value: "v1.37.3", Partial: true}, "Began joining the cluster at 10.0.0.1:6443, at Kubernetes v1.37.3, and stopped part way."},
		{Change{Kind: ChangeControlPlane, Path: containerdSocket, Value: "v1.37.3", Partial: true}, "Began creating the cluster's control plane, at Kubernetes v1.37.3, and stopped part way."},
		{Change{Kind: ChangeKubeconfig, Name: "ops", Path: "/home/ops/.kube/config", Files: []string{"/home/ops/.kube"}},
			"Gave ops a copy of the cluster's admin kubeconfig, as /home/ops/.kube/config, so it can run kubectl."},
		{Change{Kind: ChangeKubeconfig, Name: "ops", Path: "/home/ops/.kube/config", Backup: "/home/ops/.kube/config.velrod-1"},
			"Gave ops a copy of the cluster's admin kubeconfig, as /home/ops/.kube/config, so it can run kubectl. The one it had there is kept as /home/ops/.kube/config.velrod-1."},
	} {
		if got := c.change.Summary(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.change, got, c.want)
		}
	}
}

func TestTerminalText(t *testing.T) {
	in := "Selecting package.\r\n(Reading database ... \r(Reading database ... 5%\r(Reading database ... 100%\r(Reading database ... 20627 files.)\nDone.\r\n"
	if got, want := terminalText(in), "Selecting package.\n(Reading database ... 20627 files.)\nDone.\n"; got != want {
		t.Errorf("terminalText = %q, want %q", got, want)
	}
}
