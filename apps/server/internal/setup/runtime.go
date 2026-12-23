package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// CRI-O's apt repository, its key kept armored, which apt reads by the .asc name, so the node needs no gpg (github.com/cri-o/packaging, checked 2026-12-04)
	crioKey     = "/etc/apt/keyrings/cri-o-apt-keyring.asc"
	crioSources = "/etc/apt/sources.list.d/cri-o.list"

	// Where containerd's getting-started guide puts the release binaries and the systemd unit (github.com/containerd/containerd/blob/main/docs/getting-started.md, checked 2026-12-05)
	containerdBin    = "/usr/local/bin/containerd"
	containerdUnit   = "/usr/local/lib/systemd/system/containerd.service"
	containerdConfig = "/etc/containerd/config.toml"
	runcBin          = "/usr/local/sbin/runc"

	// curl gives up after 30 s without an answer or a minute below 1 kB/s, and tries again three times (curl.se/docs/manpage.html, checked 2026-12-05)
	curl = "curl -fsSL --retry 3 --connect-timeout 30 --speed-limit 1024 --speed-time 60"
)

// What containerd makes as it first starts: its root, its state and its opt plugin's directory, as its default config
// has them, and the directory for CNI configs its CRI plugin watches, /etc/cni/net.d
var containerdData = []string{"/var/lib/containerd", "/run/containerd", "/opt/containerd", "/etc/cni"}

// What CRI-O makes as it first starts, as measured with CRI-O 1.37 on Debian 13: its image storage and its run root,
// its state, its Pods' logs and hooks directory, the directory for CNI plugins, the auth and policies directories in
// its package's /etc/crio, the files that say it shut down cleanly, in its package's /var/lib/crio, and the directory
// for its Pods' network namespaces
var crioData = []string{"/var/lib/containers", "/run/containers", "/run/crio", "/var/log/crio", "/usr/share/containers", "/opt/cni",
	"/etc/crio/auth", "/etc/crio/policies", "/var/lib/crio/clean.shutdown", "/var/lib/crio/clean.shutdown.supported", "/run/netns"}

// The packages that would put a second containerd or runc beside the ones from their projects' releases: the
// distribution's, and Docker's containerd.io
var containerdConflicts = []string{"containerd", "containerd.io", "runc"}

// Docker's packages, which need one of those: removing it would remove Docker, so the checks stop setup first
var dockerEngines = []string{"docker.io", "docker-ce"}

// installPackages installs what kubeadm needs on the node: the cluster's container runtime, set up for the kubelet,
// then kubelet, kubeadm and kubectl at kubernetes, as installKubernetes takes it. It returns what it changed, including
// on failure.
func installPackages(ctx context.Context, n *node, c clusters.Cluster, runID uuid.UUID, kubernetes string) ([]Change, error) {
	s := &stageChanges{node: n, suffix: ".velrod-" + runID.String()[:8]}
	err := s.installRuntime(ctx, c)
	if err == nil {
		err = s.installKubernetes(ctx, kubernetes)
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
	start, err := s.clock(ctx)
	if err != nil {
		return err
	}
	ran := s.change(ctx, apt.Get+" "+args, "")
	// What it changed counts even when it failed part way
	after, err := s.packages(ctx)
	if err != nil {
		return cmp.Or(ran, err)
	}
	var changes []Change
	var installed []string
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if was, ok := before[name]; !ok || was != after[name] {
			changes = append(changes, Change{Kind: ChangePackage, Name: name, Value: after[name], Previous: was})
			if !ok {
				installed = append(installed, name)
			}
		}
	}
	if len(installed) > 0 {
		kept, err := s.keptDirs(ctx, installed, start)
		if err != nil {
			s.changes = append(s.changes, changes...)
			return cmp.Or(ran, err)
		}
		for i := range changes {
			changes[i].Files = kept[changes[i].Name]
		}
	}
	s.changes = append(s.changes, changes...)
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[name]; !ok {
			s.changes = append(s.changes, Change{Kind: ChangePackageRemoved, Name: name, Previous: before[name]})
		}
	}
	return ran
}

// clock reads the node's clock, in seconds since 1970.
func (n *node) clock(ctx context.Context) (int64, error) {
	out, ok, err := n.read(ctx, "date +%s")
	if err != nil {
		return 0, err
	}
	now, perr := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if !ok || perr != nil {
		return 0, fmt.Errorf("couldn't read the server's clock: %q", strings.TrimSpace(out))
	}
	return now, nil
}

// keptDirs finds the directories each of pkgs ships that were on the node before start, as their birth times say, and
// that only packages among pkgs own. dpkg would remove them with those packages once they're empty, though they were
// there before, so undoing keeps them. A directory whose birth time the filesystem doesn't keep counts as there before.
func (s *stageChanges) keptDirs(ctx context.Context, pkgs []string, start int64) (map[string][]string, error) {
	out, ok, err := s.read(ctx, fmt.Sprintf(`start=%d; for p in %s; do dpkg-query -L "$p" | while IFS= read -r d; do
  if [ ! -d "$d" ] || [ -L "$d" ]; then continue; fi
  b=$(stat -c %%W "$d"); case "$b" in ''|0|*[!0-9]*) ;; *) if [ "$b" -ge "$start" ]; then continue; fi ;; esac
  printf '%%s\t%%s\t%%s\n' "$p" "$d" "$(dpkg-query -S "$d" 2>/dev/null | grep -v '^diversion' | sed -n '1s/: .*//p')"
done; done`, start, quoteAll(pkgs)))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("couldn't list the directories %s ship", prose.JoinAnd(pkgs))
	}
	kept := map[string][]string{}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || fields[2] == "" {
			continue
		}
		owners := strings.Split(fields[2], ", ")
		if !slices.ContainsFunc(owners, func(o string) bool { return !slices.Contains(pkgs, baseName(o)) }) {
			kept[fields[0]] = append(kept[fields[0]], fields[1])
		}
	}
	return kept, nil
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
	s.log(runlog.Info, fmt.Sprintf("Installing %s, which adding the repository needs.", prose.JoinAnd(missing)))
	if err := s.change(ctx, apt.Update, ""); err != nil {
		return err
	}
	return s.apt(ctx, "install "+strings.Join(missing, " "))
}

// fetch downloads url on the node, as text, for a key that's then written like any other file.
func (s *stageChanges) fetch(ctx context.Context, url string) (string, error) {
	out, ok, err := s.read(ctx, curl+" "+remote.Quote(url))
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
		s.log(runlog.Info, fmt.Sprintf("Removing %s, which would put a second containerd or runc beside the ones from their projects' releases.", prose.JoinAnd(conflicts)))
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

	dir, done, err := s.tempDir(ctx)
	defer done()
	if err != nil {
		return err
	}

	before := len(s.changes)
	version, err := s.installContainerdRelease(ctx, dir, arch)
	if err != nil {
		return err
	}
	if err := s.installRunc(ctx, dir, arch); err != nil {
		return err
	}

	// The unit from the same release, which the guide takes from containerd's repository
	unit, ok, err := s.read(ctx, curl+" "+remote.Quote("https://raw.githubusercontent.com/containerd/containerd/v"+version+"/containerd.service"))
	if err != nil {
		return err
	}
	if !ok || !strings.Contains(unit, "ExecStart="+containerdBin) {
		return fmt.Errorf("couldn't download containerd %s's systemd unit", version)
	}
	if err := s.makeDirs(ctx, path.Dir(containerdUnit), path.Dir(containerdConfig)); err != nil {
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
		// The data directories it makes as it starts, unless an earlier containerd made them, are setup's
		if err := s.recordRuntimeData(ctx, "containerd", containerdData); err != nil {
			return err
		}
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
	if err := s.change(ctx, "cd "+remote.Quote(dir)+" && sha256sum -c --strict "+remote.Quote(name+".sha256sum"), ""); err != nil {
		return "", err
	}
	list, ok, err := s.read(ctx, "tar -tzf "+remote.Quote(archive))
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
		"tar Cxzvf /usr/local "+remote.Quote(archive))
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
	if err := s.change(ctx, "cd "+remote.Quote(dir)+" && grep "+remote.Quote(" runc."+arch+"$")+" runc.sha256sum | sha256sum -c --strict -", ""); err != nil {
		return err
	}
	return s.installRelease(ctx, Change{Kind: ChangeRelease, Name: "runc", Value: latest, Previous: current, Files: []string{runcBin}},
		"install -m 755 "+remote.Quote(binary)+" "+runcBin)
}

// installRelease runs install, which puts change's files in place, keeping those it replaces, and records change.
func (s *stageChanges) installRelease(ctx context.Context, change Change, install string) error {
	existing, err := s.existing(ctx, change.Files)
	if err != nil {
		return err
	}
	for _, f := range existing {
		if err := s.change(ctx, "cp -p "+remote.Quote(f)+" "+remote.Quote(f+s.suffix), ""); err != nil {
			return err
		}
		change.Backup = s.suffix
	}
	err = s.change(ctx, install, "")
	// Put in place in part, it counts as changed, for undoing
	s.changes = append(s.changes, change)
	return err
}

// makeDirs makes those of dirs that don't exist, with any of their parents missing, and records each it makes,
// parents first.
func (s *stageChanges) makeDirs(ctx context.Context, dirs ...string) error {
	var all []string
	for _, dir := range dirs {
		var chain []string
		for d := dir; d != "/"; d = path.Dir(d) {
			chain = append([]string{d}, chain...)
		}
		for _, d := range chain {
			if !slices.Contains(all, d) {
				all = append(all, d)
			}
		}
	}
	existing, err := s.existing(ctx, all)
	if err != nil {
		return err
	}
	var missing []string
	for _, d := range all {
		if !slices.Contains(existing, d) {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	err = s.change(ctx, "install -d -m 0755 "+quoteAll(missing), "")
	// Made in part, they count as made, for undoing
	for _, d := range missing {
		s.changes = append(s.changes, Change{Kind: ChangeDirectory, Path: d})
	}
	return err
}

// recordRuntimeData records those of a runtime's data directories that don't exist yet, which it makes as it starts.
func (s *stageChanges) recordRuntimeData(ctx context.Context, runtime string, dirs []string) error {
	existing, err := s.existing(ctx, dirs)
	if err != nil {
		return err
	}
	var missing []string
	for _, d := range dirs {
		if !slices.Contains(existing, d) {
			missing = append(missing, d)
		}
	}
	if len(missing) > 0 {
		s.changes = append(s.changes, Change{Kind: ChangeRuntimeData, Name: runtime, Files: missing})
	}
	return nil
}

// existing returns those of paths that exist on the node.
func (n *node) existing(ctx context.Context, paths []string) ([]string, error) {
	out, _, err := n.read(ctx, "for f in "+quoteAll(paths)+`; do if [ -e "$f" ]; then echo "$f"; fi; done`)
	return strings.Fields(out), err
}

// latestRelease reads the version of a GitHub project's latest release, without its v, from where github.com sends its
// latest release page. Unlike GitHub's API, that doesn't limit nodes to 60 lookups an hour.
func (s *stageChanges) latestRelease(ctx context.Context, repo string) (string, error) {
	out, ok, err := s.read(ctx, curl+" -I -o /dev/null -w '%{url_effective}' "+remote.Quote("https://github.com/"+repo+"/releases/latest"))
	if err != nil {
		return "", err
	}
	_, tag, found := strings.Cut(strings.TrimSpace(out), "/releases/tag/v")
	if !ok || !found || releaseVersion(tag) != tag {
		return "", fmt.Errorf("couldn't find %s's latest release on github.com", repo)
	}
	return tag, nil
}

// tempDir makes a directory on the node, named for the run, for what a stage needs only while it goes on. done removes
// it, and is there to call even when it couldn't be made.
func (s *stageChanges) tempDir(ctx context.Context) (dir string, done func(), err error) {
	dir = "/var/tmp/" + strings.TrimPrefix(s.suffix, ".")
	if err := s.change(ctx, "install -d -m 0700 "+remote.Quote(dir), ""); err != nil {
		return "", func() {}, err
	}
	return dir, func() { _ = s.change(context.WithoutCancel(ctx), "rm -rf "+remote.Quote(dir), "") }, nil
}

// download downloads url into dir on the node, keeping its name, and returns where it put it.
func (s *stageChanges) download(ctx context.Context, dir, url string) (string, error) {
	file := dir + "/" + path.Base(url)
	return file, s.change(ctx, curl+" -o "+remote.Quote(file)+" "+remote.Quote(url), "")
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
	if _, configured, err := s.read(ctx, "grep -rqs "+remote.Quote("isv:/cri-o:/stable:/v"+kubernetesVersion+"/")+" /etc/apt/sources.list /etc/apt/sources.list.d"); err != nil {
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
		if err := s.makeDirs(ctx, "/etc/apt/keyrings"); err != nil {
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
	if err := s.change(ctx, apt.Update, ""); err != nil {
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
		if err := s.recordRuntimeData(ctx, "crio", crioData); err != nil {
			return err
		}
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
