package setup

import (
	"context"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/remote"
	"github.com/darseen/velrod/apps/server/internal/runlog"
)

const defaultContainerdConfig = "version = 4\n[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]\n  ShimCgroup = ''\n  SystemdCgroup = false\n"

// fakeNode plays a Debian server for the commands the stages run as root: its packages, what its apt repositories
// offer, its files and services, and containerd's and CRI-O's state. It records the commands that change it.
type fakeNode struct {
	installed map[string]string
	// repo holds what the apt repositories offer once the right ones are added: a version, and what else it installs
	repo     map[string]repoPackage
	files    map[string]string
	urls     map[string]string
	services map[string]string
	active   map[string]bool
	changed  []string
	// fail makes a changing command exit with status 100, printing what's given
	fail map[string]string
	// noCRI keeps containerd's CRI service off whatever its config says
	noCRI bool
}

type repoPackage struct {
	version string
	// needs is the repository file that offers it, empty for the distribution's own
	needs string
	deps  []string
}

const dockerArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\ndocker\n-----END PGP PUBLIC KEY BLOCK-----\n"
const crioArmoredKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\ncri-o\n-----END PGP PUBLIC KEY BLOCK-----\n"

func newFakeNode() *fakeNode {
	return &fakeNode{
		installed: map[string]string{"ca-certificates": "20250419", "curl": "8.14.1-2", "runc": "1.1.15+ds1-2"},
		repo: map[string]repoPackage{
			"containerd.io": {version: "2.4.2-4~debian.13~trixie", needs: dockerSources},
			"cri-o":         {version: "1.37.0-1.1", needs: crioSources, deps: []string{"conntrack"}},
			"conntrack":     {version: "1:1.4.8-2"},
			"curl":          {version: "8.14.1-2", deps: []string{"libcurl4t64"}},
			"libcurl4t64":   {version: "8.14.1-2"},
		},
		files: map[string]string{"/etc/apt/sources.list.d/debian.sources": "URIs: http://deb.debian.org/debian\n"},
		urls: map[string]string{
			"https://download.docker.com/linux/debian/gpg":                                         dockerArmoredKey,
			"https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v1.37/deb/Release.key": crioArmoredKey,
		},
		services: map[string]string{},
		active:   map[string]bool{},
		fail:     map[string]string{},
	}
}

func (m *fakeNode) Close() error { return nil }

var (
	grepRe  = regexp.MustCompile(`^grep -rqs (\S+) /etc/apt/sources.list /etc/apt/sources.list.d$`)
	curlRe  = regexp.MustCompile(`^curl -fsSL --retry 3 '([^']*)'$`)
	catRe   = regexp.MustCompile(`^cat ('[^']*')$`)
	cpRe    = regexp.MustCompile(`^cp -p ('[^']*') ('[^']*')$`)
	writeRe = regexp.MustCompile(`^cat > ('[^']*') && chmod 0644 '[^']*'$`)
)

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
	case strings.HasPrefix(c, ". /etc/os-release"):
		return ok("debian||trixie\namd64\n")
	case grepRe.MatchString(c):
		want := unquote(grepRe.FindStringSubmatch(c)[1])
		return when(slices.ContainsFunc(slices.Collect(maps.Values(m.files)), func(content string) bool { return strings.Contains(content, want) }))
	case curlRe.MatchString(c):
		if body, found := m.urls[curlRe.FindStringSubmatch(c)[1]]; found {
			return ok(body)
		}
		return remote.Output{ExitCode: 22}
	case catRe.MatchString(c):
		if content, exists := m.files[unquote(catRe.FindStringSubmatch(c)[1])]; exists {
			return ok(content)
		}
		return failed
	case strings.HasPrefix(c, "systemctl is-enabled "):
		state := m.services[strings.TrimPrefix(c, "systemctl is-enabled ")]
		return remote.Output{Stdout: []byte(state + "\n"), ExitCode: map[bool]int{true: 0, false: 1}[state == "enabled"]}
	case strings.HasPrefix(c, "systemctl is-active --quiet "):
		return when(m.active[strings.TrimPrefix(c, "systemctl is-active --quiet ")])
	case c == "containerd config default":
		if m.installed["containerd.io"] == "" {
			return remote.Output{ExitCode: 127}
		}
		return ok(defaultContainerdConfig)
	case strings.HasPrefix(c, "ctr plugins ls"):
		if m.active["containerd"] && !m.noCRI && !strings.Contains(m.files[containerdConfig], `disabled_plugins = ["cri"]`) {
			return ok("ok\n")
		}
		return ok("")
	case c == "containerd config dump":
		return ok(m.files[containerdConfig])
	case c == "test -S /var/run/crio/crio.sock":
		return when(m.active["crio"])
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
			}
		case "install":
			for _, name := range strings.Fields(names) {
				if !m.install(name) {
					return remote.Output{Stdout: []byte("E: Unable to locate package " + name + "\n"), ExitCode: 100}
				}
			}
		}
		return remote.Output{Stdout: []byte("Reading package lists...\n")}
	}
	switch {
	case c == "install -m 0755 -d /etc/apt/keyrings":
	case cpRe.MatchString(c):
		sub := cpRe.FindStringSubmatch(c)
		m.files[unquote(sub[2])] = m.files[unquote(sub[1])]
	case writeRe.MatchString(c):
		m.files[unquote(writeRe.FindStringSubmatch(c)[1])] = stdin
	case strings.HasPrefix(c, "systemctl enable "):
		m.services[strings.TrimPrefix(c, "systemctl enable ")] = "enabled"
	case strings.HasPrefix(c, "systemctl restart "), strings.HasPrefix(c, "systemctl start "):
		m.active[c[strings.LastIndex(c, " ")+1:]] = true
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
	m.installed[name] = p.version
	for _, dep := range p.deps {
		m.install(dep)
	}
	switch name {
	case "containerd.io":
		// Docker's package turns the CRI service off, and starts containerd
		if _, exists := m.files[containerdConfig]; !exists {
			m.files[containerdConfig] = `disabled_plugins = ["cri"]` + "\n"
		}
		m.services["containerd"], m.active["containerd"] = "enabled", true
	case "cri-o":
		m.services["crio"] = "disabled"
	}
	return true
}

func runStageOn(t *testing.T, m *fakeNode, runtime clusters.Runtime) ([]Change, error, []string) {
	t.Helper()
	var log []string
	n := &node{s: m, sudo: true, log: func(l runlog.Level, msg string) { log = append(log, string(l)+" "+msg) }}
	runID := uuid.MustParse("01a24117-0000-7000-8000-000000000000")
	changes, err := installRuntime(t.Context(), n, clusters.Cluster{ContainerRuntime: runtime, KubernetesVersion: "1.37"}, runID)
	return changes, err, log
}

func TestInstallContainerd(t *testing.T) {
	m := newFakeNode()
	changes, err, log := runStageOn(t, m, clusters.RuntimeContainerd)
	if err != nil {
		t.Fatalf("installRuntime: %v\n%s", err, strings.Join(log, "\n"))
	}
	want := []Change{
		{Kind: ChangePackageRemoved, Name: "runc", Previous: "1.1.15+ds1-2"},
		{Kind: ChangeFile, Path: dockerKey},
		{Kind: ChangeFile, Path: dockerSources},
		{Kind: ChangePackage, Name: "containerd.io", Value: "2.4.2-4~debian.13~trixie"},
		// Replacing the config Docker's package wrote, which turns the CRI service off
		{Kind: ChangeFile, Path: containerdConfig, Backup: containerdConfig + ".velrod-01a24117"},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v\nwant %+v", changes, want)
	}
	wantSources := "Types: deb\nURIs: https://download.docker.com/linux/debian\nSuites: trixie\nComponents: stable\nArchitectures: amd64\nSigned-By: /etc/apt/keyrings/docker.asc\n"
	if m.files[dockerSources] != wantSources || m.files[dockerKey] != dockerArmoredKey {
		t.Errorf("sources %q, key %q", m.files[dockerSources], m.files[dockerKey])
	}
	if got := m.files[containerdConfig]; got != strings.Replace(defaultContainerdConfig, "SystemdCgroup = false", "SystemdCgroup = true", 1) {
		t.Errorf("config = %q", got)
	}
	if !slices.Contains(m.changed, "systemctl restart containerd") {
		t.Errorf("containerd wasn't restarted for its config: %q", m.changed)
	}
	// The key isn't worth a log line a line; the sources are
	joined := strings.Join(log, "\n")
	if strings.Contains(joined, "docker\n") || !strings.Contains(joined, "info   Suites: trixie") || !strings.Contains(joined, "info Removing runc, which conflict") {
		t.Errorf("log:\n%s", joined)
	}

	// Again, on the node as it's left: nothing to change, and no restart
	m.changed = nil
	changes, err, _ = runStageOn(t, m, clusters.RuntimeContainerd)
	if err != nil || len(changes) != 0 || slices.Contains(m.changed, "systemctl restart containerd") {
		t.Errorf("second run: changes %+v, err %v, ran %q", changes, err, m.changed)
	}
}

func TestInstallContainerdBesideDockerEngine(t *testing.T) {
	m := newFakeNode()
	delete(m.installed, "runc")
	// Docker Engine's own repository, in the one-line format, and the containerd 1 it came with
	m.files["/etc/apt/sources.list.d/docker.list"] = "deb [signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/debian trixie stable\n"
	m.repo["containerd.io"] = repoPackage{version: "2.4.2-4~debian.13~trixie", needs: "/etc/apt/sources.list.d/docker.list"}
	m.installed["containerd.io"] = "1.7.28-1~debian.13~trixie"
	changes, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
	want := []Change{
		{Kind: ChangePackage, Name: "containerd.io", Value: "2.4.2-4~debian.13~trixie", Previous: "1.7.28-1~debian.13~trixie"},
		{Kind: ChangeFile, Path: containerdConfig, Backup: containerdConfig + ".velrod-01a24117"},
	}
	if err != nil || !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %+v, %v; want %+v", changes, err, want)
	}
	// Adding the repository a second time would make apt fail
	if _, added := m.files[dockerSources]; added {
		t.Error("Docker's repository was added again")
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
	if err != nil || len(changes) < 2 || changes[0] != (Change{Kind: ChangePackage, Name: "curl", Value: "8.14.1-2"}) ||
		changes[1] != (Change{Kind: ChangePackage, Name: "libcurl4t64", Value: "8.14.1-2"}) {
		t.Errorf("changes = %+v, %v", changes, err)
	}
}

func TestInstallRuntimeFailures(t *testing.T) {
	t.Run("apt fails", func(t *testing.T) {
		m := newFakeNode()
		install := aptGet + " install containerd.io"
		m.fail[install] = "E: Failed to fetch https://download.docker.com/linux/debian/dists/trixie/stable/binary-amd64/Packages  404  Not Found\n"
		changes, err, log := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || !strings.Contains(err.Error(), "exited with status 100: E: Failed to fetch") {
			t.Errorf("err = %v", err)
		}
		// What it changed before is kept, for undoing
		if len(changes) != 3 || changes[2].Path != dockerSources {
			t.Errorf("changes = %+v", changes)
		}
		if !slices.Contains(log, "info   E: Failed to fetch https://download.docker.com/linux/debian/dists/trixie/stable/binary-amd64/Packages  404  Not Found") {
			t.Errorf("apt's output isn't logged:\n%s", strings.Join(log, "\n"))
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
	t.Run("a key that isn't one", func(t *testing.T) {
		m := newFakeNode()
		m.urls["https://download.docker.com/linux/debian/gpg"] = "<html>blocked</html>"
		_, err, _ := runStageOn(t, m, clusters.RuntimeContainerd)
		if err == nil || err.Error() != "couldn't download https://download.docker.com/linux/debian/gpg" {
			t.Errorf("err = %v", err)
		}
	})
}

func TestChangeSummaries(t *testing.T) {
	got := map[string]string{}
	for _, c := range []Change{
		{Kind: ChangeFile, Path: "/etc/containerd/config.toml", Backup: "/etc/containerd/config.toml.velrod-1"},
		{Kind: ChangeFile, Path: dockerSources},
		{Kind: ChangePackage, Name: "containerd.io", Value: "2.4.2-4"},
		{Kind: ChangePackage, Name: "containerd.io", Value: "2.4.2-4", Previous: "1.7.28-1"},
		{Kind: ChangePackageRemoved, Name: "runc", Previous: "1.1.15"},
		{Kind: ChangeService, Name: "crio", Previous: "disabled"},
	} {
		got[string(c.Kind)+" "+c.Path+c.Previous] = c.Summary()
	}
	want := map[string]string{
		"file /etc/containerd/config.toml": "Changed /etc/containerd/config.toml, keeping the one before as /etc/containerd/config.toml.velrod-1.",
		"file " + dockerSources:            "Created " + dockerSources + ".",
		"package ":                         "Installed containerd.io 2.4.2-4.",
		"package 1.7.28-1":                 "Upgraded containerd.io to 2.4.2-4, from 1.7.28-1.",
		"package-removed 1.1.15":           "Removed runc 1.1.15.",
		"service disabled":                 "Turned crio on, now and at boot.",
	}
	if !maps.Equal(got, want) {
		t.Errorf("summaries = %v", got)
	}
}

func TestTerminalText(t *testing.T) {
	in := "Selecting package.\r\n(Reading database ... \r(Reading database ... 5%\r(Reading database ... 100%\r(Reading database ... 20627 files.)\nDone.\r\n"
	if got, want := terminalText(in), "Selecting package.\n(Reading database ... 20627 files.)\nDone.\n"; got != want {
		t.Errorf("terminalText = %q, want %q", got, want)
	}
}
