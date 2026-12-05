package setup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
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
	// The kernel's settings, the runtime's images, and the iptables rules, one per line
	sysctl map[string]string
	images []string
	rules  []string
	// kubeadmConfig is the config kubeadm init was last given; notReady is how many more times the control plane's
	// Pods report not ready, or -1 for ever
	kubeadmConfig string
	notReady      int
}

type repoPackage struct {
	version string
	// needs is the repository file that offers it, empty for the distribution's own
	needs string
	deps  []string
}

const crioArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\ncri-o\n-----END PGP PUBLIC KEY BLOCK-----\n"
const kubernetesArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\nkubernetes\n-----END PGP PUBLIC KEY BLOCK-----\n"
const fakeContainerdUnit = "[Service]\nExecStart=/usr/local/bin/containerd\n"

func newFakeNode() *fakeNode {
	m := &fakeNode{
		installed: map[string]string{"ca-certificates": "20250419", "curl": "8.14.1-2", "runc": "1.1.15+ds1-2"},
		repo: map[string]repoPackage{
			"cri-o":       {version: "1.37.0-1.1", needs: crioSources, deps: []string{"conntrack"}},
			"conntrack":   {version: "1:1.4.8-2"},
			"curl":        {version: "8.14.1-2", deps: []string{"libcurl4t64"}},
			"libcurl4t64": {version: "8.14.1-2"},
			// As pkgs.k8s.io has them, the kubelet needing the CNI plugins' package
			"kubelet":        {version: "1.37.3-1.1", needs: kubernetesSources, deps: []string{"kubernetes-cni"}},
			"kubeadm":        {version: "1.37.3-1.1", needs: kubernetesSources},
			"kubectl":        {version: "1.37.3-1.1", needs: kubernetesSources},
			"kubernetes-cni": {version: "1.9.1-1.1", needs: kubernetesSources},
			"cri-tools":      {version: "1.37.0-1.1", needs: kubernetesSources},
			// The distribution's, and Docker's from a repository the server has already, for putting back what setup removes
			"runc":          {version: "1.1.15+ds1-2"},
			"containerd.io": {version: "2.4.2-4~debian.13~trixie"},
		},
		files: map[string]string{"/etc/apt/sources.list.d/debian.sources": "URIs: http://deb.debian.org/debian\n"},
		urls: map[string]string{
			"https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v1.37/deb/Release.key": crioArmoredKey,
			"https://pkgs.k8s.io/core:/stable:/v1.37/deb/Release.key":                              kubernetesArmoredKey,
			"https://raw.githubusercontent.com/containerd/containerd/v2.4.3/containerd.service":    fakeContainerdUnit,
			"https://raw.githubusercontent.com/containerd/containerd/v2.4.4/containerd.service":    fakeContainerdUnit,
			"https://github.com/containerd/containerd/releases/latest":                             "https://github.com/containerd/containerd/releases/tag/v2.4.3",
			"https://github.com/opencontainers/runc/releases/latest":                               "https://github.com/opencontainers/runc/releases/tag/v1.6.0",
		},
		services: map[string]string{},
		active:   map[string]bool{},
		held:     map[string]bool{},
		fail:     map[string]string{},
		sysctl: map[string]string{"kernel.keys.root_maxbytes": "25000000", "kernel.keys.root_maxkeys": "1000000", "kernel.panic": "0",
			"kernel.panic_on_oops": "0", "vm.overcommit_memory": "0", "vm.panic_on_oom": "0", "net.ipv4.conf.all.route_localnet": "0",
			"net.ipv4.ip_forward": "1"},
		// The server's own firewall rule, which outlasts the cluster
		rules: []string{"-A INPUT -p tcp --dport 22 -j ACCEPT"},
	}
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
	grepRe     = regexp.MustCompile(`^grep -rqs (\S+) /etc/apt/sources.list /etc/apt/sources.list.d$`)
	curlRe     = regexp.MustCompile(`^` + regexp.QuoteMeta(curl) + ` '([^']*)'$`)
	latestRe   = regexp.MustCompile(`^` + regexp.QuoteMeta(curl) + ` -I -o /dev/null -w '%\{url_effective\}' '([^']*)'$`)
	downloadRe = regexp.MustCompile(`^` + regexp.QuoteMeta(curl) + ` -o '([^']*)' '([^']*)'$`)
	catRe      = regexp.MustCompile(`^cat ('[^']*')$`)
	cpRe       = regexp.MustCompile(`^cp -p ('[^']*') ('[^']*')$`)
	writeRe    = regexp.MustCompile(`^cat > ('[^']*') && chmod 0644 '[^']*'$`)
	sumRe      = regexp.MustCompile(`^cd '([^']*)' && sha256sum -c --strict '([^']*)'$`)
	runcSumRe  = regexp.MustCompile(`^cd '([^']*)' && grep ' (runc\.\w+)\$' runc.sha256sum \| sha256sum -c --strict -$`)
	listRe     = regexp.MustCompile(`^tar -tzf '([^']*)'$`)
	extractRe  = regexp.MustCompile(`^tar Cxzvf /usr/local '([^']*)'$`)
	installRe  = regexp.MustCompile(`^install -m 755 '([^']*)' (\S+)$`)
	existingRe = regexp.MustCompile(`^for f in (.*); do if \[ -e "\$f" \]; then echo "\$f"; fi; done$`)
	restoreRe  = regexp.MustCompile(`^for f in (.*); do if \[ -e "\$f(\S+)" \]; then mv -f .*; else rm -f "\$f"; fi; done$`)
	mvRe       = regexp.MustCompile(`^mv -f ('[^']*') ('[^']*')$`)
	simulateRe = regexp.MustCompile(`^apt-get -s -q purge (.+)$`)
	crictlRe   = regexp.MustCompile(`^crictl --config /dev/null --runtime-endpoint (\S+) (.+)$`)
	resetRe    = regexp.MustCompile(`^kubeadm reset --force --cri-socket (\S+) --cleanup-tmp-dir$`)
)

// What kubeadm init makes: the files reset removes, and the directories it leaves
var (
	kubeadmFiles = []string{adminConf, "/etc/kubernetes/kubelet.conf", "/etc/kubernetes/manifests/kube-apiserver.yaml", "/etc/kubernetes/pki/ca.crt",
		"/var/lib/etcd/member/snap/db", "/var/lib/kubelet/config.yaml"}
	controlPlaneImages = []string{"sha256:apiserver", "sha256:controller-manager", "sha256:scheduler", "sha256:proxy", "sha256:coredns", "sha256:pause", "sha256:etcd"}
)

// services are the services packages bring, which go with them
var services = map[string]string{"kubelet": "kubelet", "cri-o": "crio", "containerd.io": "containerd"}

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
			if _, exists := m.files[unquote(f)]; exists {
				out.WriteString(unquote(f) + "\n")
			}
		}
		return ok(out.String())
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
	case strings.HasPrefix(c, kubectl+" get --raw "):
		if _, up := m.files[adminConf]; !up || !m.active["kubelet"] {
			return failed
		}
		ready := "True"
		if m.notReady != 0 {
			m.notReady--
			ready = "False"
		}
		var pods []string
		for _, component := range controlPlaneComponents {
			pods = append(pods, fmt.Sprintf(`{"metadata":{"labels":{"component":%q,"tier":"control-plane"}},"spec":{"nodeName":"cp-1"},"status":{"conditions":[{"type":"Ready","status":%q}]}}`, component, ready))
		}
		return ok(`{"kind":"PodList","items":[` + strings.Join(pods, ",") + `]}`)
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
	if args, ok := strings.CutPrefix(c, aptGet+" "); ok {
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
			for _, name := range m.purged(strings.Fields(names)) {
				delete(m.installed, name)
				if service, ok := services[name]; ok {
					delete(m.services, service)
					delete(m.active, service)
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
	case c == "install -m 0755 -d /etc/apt/keyrings":
	case strings.HasPrefix(c, "install -d "), c == "systemctl daemon-reload":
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
		m.active[strings.TrimPrefix(c, "systemctl stop ")] = false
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
	case strings.HasPrefix(c, "rm -rf "):
		for _, dir := range strings.Fields(strings.TrimPrefix(c, "rm -rf ")) {
			dir = unquote(dir)
			for f := range m.files {
				if f == dir || strings.HasPrefix(f, dir+"/") {
					delete(m.files, f)
				}
			}
		}
	case c == "kubeadm config images pull --config /dev/stdin":
		for _, image := range controlPlaneImages {
			if !slices.Contains(m.images, image) {
				m.images = append(m.images, image)
			}
		}
	case c == "kubeadm init --config /dev/stdin --skip-token-print":
		if _, there := m.files[adminConf]; there {
			return remote.Output{Stdout: []byte("[ERROR FileAvailable--etc-kubernetes-admin.conf]: /etc/kubernetes/admin.conf already exists\n"), ExitCode: 1}
		}
		m.kubeadmConfig = stdin
		for _, f := range kubeadmFiles {
			m.files[f] = "kubeadm"
		}
		for _, dir := range controlPlaneDirs {
			m.files[dir] = "directory"
		}
		m.active["kubelet"], m.active["kubepods.slice"] = true, true
		for key, value := range map[string]string{"kernel.panic": "10", "kernel.panic_on_oops": "1", "vm.overcommit_memory": "1", "net.ipv4.conf.all.route_localnet": "1"} {
			m.sysctl[key] = value
		}
		m.rules = append(m.rules, ":KUBE-SERVICES - [0:0]", "-A OUTPUT -m comment --comment \"kubernetes service portals\" -j KUBE-SERVICES", "-A KUBE-FIREWALL -j DROP")
		return remote.Output{Stdout: []byte("Your Kubernetes control-plane has initialized successfully!\n\nkubeadm join 10.0.0.1:6443 --token <value withheld> \\\n")}
	case resetRe.MatchString(c):
		// It removes its files and empties the directories, which stay
		for _, f := range kubeadmFiles {
			delete(m.files, f)
		}
		m.active["kubelet"] = false
	case strings.HasPrefix(c, "for t in iptables ip6tables; do "):
		m.rules = slices.DeleteFunc(m.rules, func(r string) bool { return strings.Contains(r, "KUBE-") })
	case strings.HasPrefix(c, "sysctl -q -e -w "):
		for _, setting := range strings.Fields(strings.TrimPrefix(c, "sysctl -q -e -w ")) {
			key, value, _ := strings.Cut(unquote(setting), "=")
			m.sysctl[key] = value
		}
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
		m.active[c[strings.LastIndex(c, " ")+1:]] = true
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
		m.services["containerd"], m.active["containerd"] = "enabled", true
	}
	return true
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
		{Kind: ChangeFile, Path: containerdUnit},
		{Kind: ChangeFile, Path: containerdConfig},
		{Kind: ChangeService, Name: "containerd", Previous: "disabled"},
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
	m.services["containerd"], m.active["containerd"] = "enabled", true
	changes, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
	want := []Change{
		{Kind: ChangePackageRemoved, Name: "containerd.io", Previous: "2.4.2-4~debian.13~trixie"},
		containerdRelease("2.4.3", ""),
		runcRelease("1.6.0"),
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
		install := aptGet + " install cri-o"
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
		{Change{Kind: ChangeControlPlane, Path: containerdSocket, Value: "v1.37.3"}, "Created the cluster's control plane with kubeadm init, at Kubernetes v1.37.3."},
		{Change{Kind: ChangeControlPlane, Path: containerdSocket, Value: "v1.37.3", Partial: true}, "Began creating the cluster's control plane, at Kubernetes v1.37.3, and stopped part way."},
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
