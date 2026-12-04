package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/runlog"
)

const (
	// Docker's apt repository, where containerd 2 comes from (docs.docker.com/engine/install, checked 2026-12-04)
	dockerKey     = "/etc/apt/keyrings/docker.asc"
	dockerSources = "/etc/apt/sources.list.d/docker.sources"
	// The CRI-O project's apt repository (github.com/cri-o/packaging, checked 2026-12-04). Its key is kept armored, as
	// Docker's is, which apt reads by the .asc name, so the node needs no gpg to unpack it
	crioKey     = "/etc/apt/keyrings/cri-o-apt-keyring.asc"
	crioSources = "/etc/apt/sources.list.d/cri-o.list"

	containerdConfig = "/etc/containerd/config.toml"

	// apt-get without questions: it keeps config files changed on the server, and waits for another apt to finish
	aptGet = "DEBIAN_FRONTEND=noninteractive apt-get -q -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold"
)

// The distribution's packages that conflict with containerd 2 from Docker's repository, as Docker's install guide
// lists them; Ubuntu also has docker-compose-v2
var dockerConflicts = []string{"docker.io", "docker-compose", "docker-compose-v2", "docker-doc", "docker-buildx", "podman-docker", "containerd", "runc"}

// installRuntime installs the cluster's container runtime from its project's apt repository, and sets it up for the
// kubelet: with its CRI service on, and the systemd cgroup driver. It returns what it changed, including on failure.
func installRuntime(ctx context.Context, n *node, c clusters.Cluster, runID uuid.UUID) ([]Change, error) {
	s := &stageChanges{node: n, suffix: ".velrod-" + runID.String()[:8]}
	var err error
	if c.ContainerRuntime == clusters.RuntimeCRIO {
		err = s.installCRIO(ctx, c.KubernetesVersion)
	} else {
		err = s.installContainerd(ctx)
	}
	return s.changes, err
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

// release reads the distribution, debian or ubuntu, as Docker's repository names them, its codename, and the
// package architecture.
func (n *node) release(ctx context.Context) (distro, codename, arch string, err error) {
	out, _, err := n.read(ctx, `. /etc/os-release && echo "$ID|$ID_LIKE|${UBUNTU_CODENAME:-$VERSION_CODENAME}" && dpkg --print-architecture`)
	if err != nil {
		return "", "", "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	fields := strings.Split(lines[0], "|")
	if len(lines) != 2 || len(fields) != 3 {
		return "", "", "", fmt.Errorf("couldn't read the distribution from %q", out)
	}
	distro = "debian"
	if fields[0] == "ubuntu" || slices.Contains(strings.Fields(fields[1]), "ubuntu") {
		distro = "ubuntu"
	}
	return distro, fields[2], strings.TrimSpace(lines[1]), nil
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
	out, ok, err := s.read(ctx, "curl -fsSL --retry 3 "+shellQuote(url))
	if err != nil {
		return "", err
	}
	if !ok || !strings.Contains(out, "BEGIN PGP PUBLIC KEY BLOCK") {
		return "", fmt.Errorf("couldn't download %s", url)
	}
	return out, nil
}

// enable turns service on, now and at boot, recording it unless it was enabled already.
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

func (s *stageChanges) installContainerd(ctx context.Context) error {
	installed, err := s.packages(ctx)
	if err != nil {
		return err
	}
	var conflicts []string
	for _, name := range dockerConflicts {
		if _, ok := installed[name]; ok {
			conflicts = append(conflicts, name)
		}
	}
	if len(conflicts) > 0 {
		s.log(runlog.Info, fmt.Sprintf("Removing %s, which conflict with containerd 2 from Docker's repository.", joinAnd(conflicts)))
		if err := s.apt(ctx, "remove "+strings.Join(conflicts, " ")); err != nil {
			return err
		}
	}

	// A server with Docker Engine has the repository already, and adding it twice makes apt fail
	if _, configured, err := s.read(ctx, "grep -rqs download.docker.com /etc/apt/sources.list /etc/apt/sources.list.d"); err != nil {
		return err
	} else if configured {
		s.log(runlog.Info, "Docker's apt repository is set up already.")
	} else {
		distro, codename, arch, err := s.release(ctx)
		if err != nil {
			return err
		}
		if err := s.ensure(ctx, "ca-certificates", "curl"); err != nil {
			return err
		}
		s.log(runlog.Info, "Adding Docker's apt repository.")
		key, err := s.fetch(ctx, "https://download.docker.com/linux/"+distro+"/gpg")
		if err != nil {
			return err
		}
		if err := s.change(ctx, "install -m 0755 -d /etc/apt/keyrings", ""); err != nil {
			return err
		}
		if err := s.write(ctx, dockerKey, key, false); err != nil {
			return err
		}
		sources := fmt.Sprintf("Types: deb\nURIs: https://download.docker.com/linux/%s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: %s\n",
			distro, codename, arch, dockerKey)
		if err := s.write(ctx, dockerSources, sources, true); err != nil {
			return err
		}
	}
	s.log(runlog.Info, "Installing containerd 2.")
	if err := s.change(ctx, aptGet+" update", ""); err != nil {
		return err
	}
	if err := s.apt(ctx, "install containerd.io"); err != nil {
		return err
	}

	// Docker's package turns the CRI service off; containerd's own default has it on, so the config starts from that
	s.log(runlog.Info, "Setting containerd up for the kubelet: its CRI service on, with the systemd cgroup driver.")
	def, ok, err := s.read(ctx, "containerd config default")
	if err != nil {
		return err
	}
	if !ok || strings.Count(def, "SystemdCgroup = false") != 1 {
		return errors.New("containerd's default config has no SystemdCgroup setting to turn on")
	}
	before := len(s.changes)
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
	plugins, _, err := s.read(ctx, `ctr plugins ls | awk '$1 == "io.containerd.grpc.v1" && $2 == "cri" { print $NF }'`)
	if err != nil {
		return err
	}
	if strings.TrimSpace(plugins) != "ok" {
		return errors.New("containerd's CRI service isn't running after the restart; journalctl -u containerd says why")
	}
	if dump, _, err := s.read(ctx, "containerd config dump"); err != nil {
		return err
	} else if !strings.Contains(dump, "SystemdCgroup = true") {
		return errors.New("containerd doesn't use the systemd cgroup driver after the restart")
	}
	return nil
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
