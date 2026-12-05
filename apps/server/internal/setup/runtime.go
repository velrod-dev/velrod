package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// The CRI-O project's apt repository (github.com/cri-o/packaging, checked 2026-12-04). Its key is kept armored,
	// which apt reads by the .asc name, so the node needs no gpg to unpack it
	crioKey     = "/etc/apt/keyrings/cri-o-apt-keyring.asc"
	crioSources = "/etc/apt/sources.list.d/cri-o.list"

	// Where containerd's getting-started guide puts the release binaries and the systemd unit
	// (github.com/containerd/containerd/blob/main/docs/getting-started.md, checked 2026-12-05)
	containerdBin    = "/usr/local/bin/containerd"
	containerdUnit   = "/usr/local/lib/systemd/system/containerd.service"
	containerdConfig = "/etc/containerd/config.toml"
	runcBin          = "/usr/local/sbin/runc"

	// curl gives up on a server that doesn't answer in 30 seconds, or a download that crawls below 1 kB/s for a minute,
	// and tries again, three times, rather than wait out the stage (curl.se/docs/manpage.html, checked 2026-12-05)
	curl = "curl -fsSL --retry 3 --connect-timeout 30 --speed-limit 1024 --speed-time 60"

	// apt-get without questions: it keeps config files changed on the server, and waits for another apt to finish
	aptGet = "DEBIAN_FRONTEND=noninteractive apt-get -q -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold"
)

// The packages that would put a second containerd or runc beside the ones from their projects' releases: the
// distribution's, and Docker's containerd.io
var containerdConflicts = []string{"containerd", "containerd.io", "runc"}

// Docker's packages, which need one of those: removing it would remove Docker, so the checks stop setup first
var dockerEngines = []string{"docker.io", "docker-ce"}

// installPackages installs what kubeadm needs on the node: the cluster's container runtime, set up for the kubelet,
// then kubelet, kubeadm and kubectl. It returns what it changed, including on failure.
func installPackages(ctx context.Context, n *node, c clusters.Cluster, runID uuid.UUID) ([]Change, error) {
	s := &stageChanges{node: n, suffix: ".velrod-" + runID.String()[:8]}
	err := s.installRuntime(ctx, c)
	if err == nil {
		err = s.installKubernetes(ctx, c.KubernetesVersion)
	}
	return s.changes, err
}

// installRuntime installs the cluster's container runtime and sets it up for the kubelet: with its CRI service on, and
// the systemd cgroup driver.
func (s *stageChanges) installRuntime(ctx context.Context, c clusters.Cluster) error {
	if c.ContainerRuntime == clusters.RuntimeCRIO {
		return s.installCRIO(ctx, c.KubernetesVersion)
	}
	return s.installContainerd(ctx)
}

// stageChanges runs a stage's steps on a node and keeps what they change.
type stageChanges struct {
	*node
	// Backups are named for the run, so another run's never overwrites them
	suffix  string
	changes []Change
}

func (s *stageChanges) write(ctx context.Context, path, content string, show bool) error {
	change, err := s.writeFile(ctx, path, content, s.suffix, show)
	if change != nil {
		s.changes = append(s.changes, *change)
	}
	return err
}

// apt runs apt-get with args, and records the packages it installed, upgraded or removed, from what's installed
// before and after it, dependencies included.
func (s *stageChanges) apt(ctx context.Context, args string) error {
	before, err := s.packages(ctx)
	if err != nil {
		return err
	}
	ran := s.change(ctx, aptGet+" "+args, "")
	// What it changed counts even when it failed part way
	after, err := s.packages(ctx)
	if err != nil {
		return cmp.Or(ran, err)
	}
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if was, ok := before[name]; !ok || was != after[name] {
			s.changes = append(s.changes, Change{Kind: ChangePackage, Name: name, Value: after[name], Previous: was})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[name]; !ok {
			s.changes = append(s.changes, Change{Kind: ChangePackageRemoved, Name: name, Previous: before[name]})
		}
	}
	return ran
}

// packages returns the installed packages and their versions.
func (n *node) packages(ctx context.Context) (map[string]string, error) {
	out, ok, err := n.read(ctx, `dpkg-query -W -f='${db:Status-Abbrev}|${binary:Package}|${Version}\n'`)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("couldn't list the installed packages")
	}
	installed := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		status, rest, _ := strings.Cut(line, "|")
		name, version, _ := strings.Cut(rest, "|")
		if strings.TrimSpace(status) == "ii" {
			installed[name] = version
		}
	}
	return installed, nil
}

// arch reads the node's package architecture, like amd64, which is what containerd and runc name their binaries by.
func (n *node) arch(ctx context.Context) (string, error) {
	out, ok, err := n.read(ctx, "dpkg --print-architecture")
	if err != nil {
		return "", err
	}
	if !ok || strings.TrimSpace(out) == "" {
		return "", errors.New("couldn't read the server's architecture")
	}
	return strings.TrimSpace(out), nil
}

// ensure installs those of names that aren't installed.
func (s *stageChanges) ensure(ctx context.Context, names ...string) error {
	installed, err := s.packages(ctx)
	if err != nil {
		return err
	}
	var missing []string
	for _, name := range names {
		if _, ok := installed[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	s.log(runlog.Info, fmt.Sprintf("Installing %s, which adding the repository needs.", joinAnd(missing)))
	if err := s.change(ctx, aptGet+" update", ""); err != nil {
		return err
	}
	return s.apt(ctx, "install "+strings.Join(missing, " "))
}

// fetch downloads url on the node, as text, for a key that's then written like any other file.
func (s *stageChanges) fetch(ctx context.Context, url string) (string, error) {
	out, ok, err := s.read(ctx, curl+" "+shellQuote(url))
	if err != nil {
		return "", err
	}
	if !ok || !strings.Contains(out, "BEGIN PGP PUBLIC KEY BLOCK") {
		return "", fmt.Errorf("couldn't download %s", url)
	}
	return out, nil
}

// enable turns service on at boot, recording it unless it was enabled already.
func (s *stageChanges) enable(ctx context.Context, service string) error {
	state, _, err := s.read(ctx, "systemctl is-enabled "+service)
	if err != nil {
		return err
	}
	if state = strings.TrimSpace(state); state == "enabled" {
		return nil
	}
	s.log(runlog.Info, fmt.Sprintf("Turning %s on at boot.", service))
	if err := s.change(ctx, "systemctl enable "+service, ""); err != nil {
		return err
	}
	s.changes = append(s.changes, Change{Kind: ChangeService, Name: service, Previous: state})
	return nil
}

// installContainerd installs containerd's and runc's latest releases from their projects, as containerd's getting-started
// guide does, and sets containerd up for the kubelet. The CNI plugins the guide also installs come with the kubelet's
// package, in the stage after.
func (s *stageChanges) installContainerd(ctx context.Context) error {
	installed, err := s.packages(ctx)
	if err != nil {
		return err
	}
	for _, name := range dockerEngines {
		if _, ok := installed[name]; ok {
			return fmt.Errorf("%s is installed, and removing its containerd would remove Docker with it; remove %s, then check the node again", name, name)
		}
	}
	var conflicts []string
	for _, name := range containerdConflicts {
		if _, ok := installed[name]; ok {
			conflicts = append(conflicts, name)
		}
	}
	if len(conflicts) > 0 {
		s.log(runlog.Info, fmt.Sprintf("Removing %s, which would put a second containerd or runc beside the ones from their projects' releases.", joinAnd(conflicts)))
		if err := s.apt(ctx, "remove "+strings.Join(conflicts, " ")); err != nil {
			return err
		}
	}
	arch, err := s.arch(ctx)
	if err != nil {
		return err
	}
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("containerd and runc publish binaries for amd64 and arm64, and this server is %s", arch)
	}
	if err := s.ensure(ctx, "ca-certificates", "curl"); err != nil {
		return err
	}

	// The downloads go in a directory named for the run, removed however the stage ends
	dir := "/var/tmp/" + strings.TrimPrefix(s.suffix, ".")
	if err := s.change(ctx, "install -d -m 0700 "+shellQuote(dir), ""); err != nil {
		return err
	}
	defer func() { _ = s.change(context.WithoutCancel(ctx), "rm -rf "+shellQuote(dir), "") }()

	before := len(s.changes)
	version, err := s.installContainerdRelease(ctx, dir, arch)
	if err != nil {
		return err
	}
	if err := s.installRunc(ctx, dir, arch); err != nil {
		return err
	}

	// The unit from the same release, which the guide takes from containerd's repository
	unit, ok, err := s.read(ctx, curl+" "+shellQuote("https://raw.githubusercontent.com/containerd/containerd/v"+version+"/containerd.service"))
	if err != nil {
		return err
	}
	if !ok || !strings.Contains(unit, "ExecStart="+containerdBin) {
		return fmt.Errorf("couldn't download containerd %s's systemd unit", version)
	}
	if err := s.change(ctx, "install -d -m 0755 "+path.Dir(containerdUnit)+" "+path.Dir(containerdConfig), ""); err != nil {
		return err
	}
	unitChanges := len(s.changes)
	if err := s.write(ctx, containerdUnit, unit, false); err != nil {
		return err
	}
	if len(s.changes) > unitChanges {
		if err := s.change(ctx, "systemctl daemon-reload", ""); err != nil {
			return err
		}
	}

	s.log(runlog.Info, "Setting containerd up for the kubelet: its CRI service on, with the systemd cgroup driver.")
	def, ok, err := s.read(ctx, containerdBin+" config default")
	if err != nil {
		return err
	}
	if !ok || strings.Count(def, "SystemdCgroup = false") != 1 {
		return errors.New("containerd's default config has no SystemdCgroup setting to turn on")
	}
	if err := s.write(ctx, containerdConfig, strings.Replace(def, "SystemdCgroup = false", "SystemdCgroup = true", 1), false); err != nil {
		return err
	}
	if err := s.enable(ctx, "containerd"); err != nil {
		return err
	}
	_, active, err := s.read(ctx, "systemctl is-active --quiet containerd")
	if err != nil {
		return err
	}
	if len(s.changes) > before || !active {
		if err := s.change(ctx, "systemctl restart containerd", ""); err != nil {
			return err
		}
	}

	// What the kubelet relies on, read back from containerd rather than assumed
	if running, err := s.installedVersion(ctx, containerdBin+" --version"); err != nil {
		return err
	} else if running != version {
		return fmt.Errorf("containerd should be at %s after installing it, but reports %q", version, running)
	}
	plugins, _, err := s.read(ctx, `/usr/local/bin/ctr plugins ls | awk '$1 == "io.containerd.grpc.v1" && $2 == "cri" { print $NF }'`)
	if err != nil {
		return err
	}
	if strings.TrimSpace(plugins) != "ok" {
		return errors.New("containerd's CRI service isn't running after the restart; journalctl -u containerd says why")
	}
	if dump, _, err := s.read(ctx, containerdBin+" config dump"); err != nil {
		return err
	} else if !strings.Contains(dump, "SystemdCgroup = true") {
		return errors.New("containerd doesn't use the systemd cgroup driver after the restart")
	}
	return nil
}

// installContainerdRelease installs containerd's latest release under /usr/local, unless it's there already, and returns
// its version.
func (s *stageChanges) installContainerdRelease(ctx context.Context, dir, arch string) (string, error) {
	latest, err := s.latestRelease(ctx, "containerd/containerd")
	if err != nil {
		return "", err
	}
	// The kubelet needs containerd 2.0 or newer
	if major, _, _ := strings.Cut(latest, "."); major == "0" || major == "1" {
		return "", fmt.Errorf("containerd's latest release is %s, and the kubelet needs 2.0 or newer", latest)
	}
	current, err := s.installedVersion(ctx, containerdBin+" --version")
	if err != nil {
		return "", err
	}
	if current == latest {
		s.log(runlog.Info, fmt.Sprintf("containerd %s, its latest release, is installed already.", latest))
		return latest, nil
	}
	s.log(runlog.Info, fmt.Sprintf("Installing containerd %s, its latest release.", latest))
	name := fmt.Sprintf("containerd-%s-linux-%s.tar.gz", latest, arch)
	url := fmt.Sprintf("https://github.com/containerd/containerd/releases/download/v%s/%s", latest, name)
	archive, err := s.download(ctx, dir, url)
	if err != nil {
		return "", err
	}
	if _, err := s.download(ctx, dir, url+".sha256sum"); err != nil {
		return "", err
	}
	if err := s.change(ctx, "cd "+shellQuote(dir)+" && sha256sum -c --strict "+shellQuote(name+".sha256sum"), ""); err != nil {
		return "", err
	}
	list, ok, err := s.read(ctx, "tar -tzf "+shellQuote(archive))
	if err != nil {
		return "", err
	}
	var files []string
	for _, entry := range strings.Fields(list) {
		if !strings.HasSuffix(entry, "/") {
			files = append(files, "/usr/local/"+strings.TrimPrefix(entry, "./"))
		}
	}
	if !ok || len(files) == 0 {
		return "", fmt.Errorf("couldn't read what %s holds", name)
	}
	return latest, s.installRelease(ctx, Change{Kind: ChangeRelease, Name: "containerd", Value: latest, Previous: current, Files: files},
		"tar Cxzvf /usr/local "+shellQuote(archive))
}

// installRunc installs runc's latest release as /usr/local/sbin/runc, unless it's there already.
func (s *stageChanges) installRunc(ctx context.Context, dir, arch string) error {
	latest, err := s.latestRelease(ctx, "opencontainers/runc")
	if err != nil {
		return err
	}
	current, err := s.installedVersion(ctx, runcBin+" --version")
	if err != nil {
		return err
	}
	if current == latest {
		s.log(runlog.Info, fmt.Sprintf("runc %s, its latest release, is installed already.", latest))
		return nil
	}
	s.log(runlog.Info, fmt.Sprintf("Installing runc %s, its latest release.", latest))
	url := "https://github.com/opencontainers/runc/releases/download/v" + latest + "/"
	binary, err := s.download(ctx, dir, url+"runc."+arch)
	if err != nil {
		return err
	}
	if _, err := s.download(ctx, dir, url+"runc.sha256sum"); err != nil {
		return err
	}
	// The sums file is signed, and has every architecture's: the line for this one is the one checked
	if err := s.change(ctx, "cd "+shellQuote(dir)+" && grep "+shellQuote(" runc."+arch+"$")+" runc.sha256sum | sha256sum -c --strict -", ""); err != nil {
		return err
	}
	return s.installRelease(ctx, Change{Kind: ChangeRelease, Name: "runc", Value: latest, Previous: current, Files: []string{runcBin}},
		"install -m 755 "+shellQuote(binary)+" "+runcBin)
}

// installRelease runs install, which puts change's files in place, keeping those it replaces, and records change.
func (s *stageChanges) installRelease(ctx context.Context, change Change, install string) error {
	existing, err := s.existing(ctx, change.Files)
	if err != nil {
		return err
	}
	for _, f := range existing {
		if err := s.change(ctx, "cp -p "+shellQuote(f)+" "+shellQuote(f+s.suffix), ""); err != nil {
			return err
		}
		change.Backup = s.suffix
	}
	err = s.change(ctx, install, "")
	// Put in place in part, it counts as changed, for undoing
	s.changes = append(s.changes, change)
	return err
}

// existing returns those of paths that exist on the node.
func (n *node) existing(ctx context.Context, paths []string) ([]string, error) {
	out, _, err := n.read(ctx, "for f in "+quoteAll(paths)+`; do if [ -e "$f" ]; then echo "$f"; fi; done`)
	return strings.Fields(out), err
}

// latestRelease reads the version of a GitHub project's latest release, without its v, from where github.com sends its
// latest release page. Unlike GitHub's API, that doesn't limit nodes to 60 lookups an hour.
func (s *stageChanges) latestRelease(ctx context.Context, repo string) (string, error) {
	out, ok, err := s.read(ctx, curl+" -I -o /dev/null -w '%{url_effective}' "+shellQuote("https://github.com/"+repo+"/releases/latest"))
	if err != nil {
		return "", err
	}
	_, tag, found := strings.Cut(strings.TrimSpace(out), "/releases/tag/v")
	if !ok || !found || releaseVersion(tag) != tag {
		return "", fmt.Errorf("couldn't find %s's latest release on github.com", repo)
	}
	return tag, nil
}

// download downloads url into dir on the node, keeping its name, and returns where it put it.
func (s *stageChanges) download(ctx context.Context, dir, url string) (string, error) {
	file := dir + "/" + path.Base(url)
	return file, s.change(ctx, curl+" -o "+shellQuote(file)+" "+shellQuote(url), "")
}

// installedVersion is the version a release's binary reports with cmd, without its v, or empty if it isn't there.
func (s *stageChanges) installedVersion(ctx context.Context, cmd string) (string, error) {
	out, ok, err := s.read(ctx, cmd)
	if err != nil || !ok {
		return "", err
	}
	for _, word := range strings.Fields(out) {
		if v := releaseVersion(strings.TrimPrefix(word, "v")); v != "" {
			return v, nil
		}
	}
	return "", nil
}

// releaseVersion is word if it's a version like 2.4.3, or empty.
func releaseVersion(word string) string {
	parts := strings.Split(word, ".")
	if len(parts) != 3 {
		return ""
	}
	for _, p := range parts {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return ""
		}
	}
	return word
}

func (s *stageChanges) installCRIO(ctx context.Context, kubernetesVersion string) error {
	// CRI-O's minor versions follow Kubernetes', one repository each
	repo := "https://download.opensuse.org/repositories/isv:/cri-o:/stable:/v" + kubernetesVersion + "/deb/"
	if _, configured, err := s.read(ctx, "grep -rqs "+shellQuote("isv:/cri-o:/stable:/v"+kubernetesVersion+"/")+" /etc/apt/sources.list /etc/apt/sources.list.d"); err != nil {
		return err
	} else if configured {
		s.log(runlog.Info, "CRI-O's apt repository is set up already.")
	} else {
		if err := s.ensure(ctx, "ca-certificates", "curl"); err != nil {
			return err
		}
		s.log(runlog.Info, fmt.Sprintf("Adding CRI-O %s's apt repository.", kubernetesVersion))
		key, err := s.fetch(ctx, repo+"Release.key")
		if err != nil {
			return err
		}
		if err := s.change(ctx, "install -m 0755 -d /etc/apt/keyrings", ""); err != nil {
			return err
		}
		if err := s.write(ctx, crioKey, key, false); err != nil {
			return err
		}
		if err := s.write(ctx, crioSources, "deb [signed-by="+crioKey+"] "+repo+" /\n", true); err != nil {
			return err
		}
	}
	s.log(runlog.Info, fmt.Sprintf("Installing CRI-O %s, which uses the systemd cgroup driver as it comes.", kubernetesVersion))
	if err := s.change(ctx, aptGet+" update", ""); err != nil {
		return err
	}
	if err := s.apt(ctx, "install cri-o"); err != nil {
		return err
	}
	if err := s.enable(ctx, "crio"); err != nil {
		return err
	}
	if _, active, err := s.read(ctx, "systemctl is-active --quiet crio"); err != nil {
		return err
	} else if !active {
		if err := s.change(ctx, "systemctl start crio", ""); err != nil {
			return err
		}
	}
	if _, ok, err := s.read(ctx, "test -S /var/run/crio/crio.sock"); err != nil {
		return err
	} else if !ok {
		return errors.New("CRI-O isn't listening on /var/run/crio/crio.sock after starting; journalctl -u crio says why")
	}
	return nil
}
