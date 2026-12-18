package setup

import (
	"context"
	"fmt"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/apt"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// Kubernetes' apt repository, one per minor version, its key kept armored as CRI-O's is (kubernetes.io/docs/setup/production-environment/tools/kubeadm/install-kubeadm, checked 2026-12-04)
	kubernetesKey     = "/etc/apt/keyrings/kubernetes-apt-keyring.asc"
	kubernetesSources = "/etc/apt/sources.list.d/kubernetes.list"
)

// kubernetesPackages are what kubeadm needs on every node: kubeadm itself, the kubelet it sets up, and kubectl
var kubernetesPackages = []string{"kubelet", "kubeadm", "kubectl"}

// versionCommands print the version of each of kubernetesPackages
var versionCommands = map[string]string{"kubelet": "kubelet --version", "kubeadm": "kubeadm version -o short", "kubectl": "kubectl version --client"}

// crictl talks to whichever runtime the node has, as kubeadm's troubleshooting docs do with it, and removes the images
// a control plane pulled when it's undone. kubeadm no longer brings it
const criTools = "cri-tools"

// installKubernetes installs kubelet, kubeadm and kubectl at want, holds them there so upgrades leave them to kubeadm,
// and turns the kubelet on at boot. kubeadm starts it when it sets the node up. It installs crictl beside them. want is
// a minor version, like 1.37, for its newest patch release, or a release, like 1.37.3, for exactly that, going down to
// it if the node has a newer one; either way from the minor version's repository.
func (s *stageChanges) installKubernetes(ctx context.Context, want string) error {
	release, err := s.useKubernetesRepo(ctx, want)
	if err != nil {
		return err
	}
	pinned, err := s.pinned(ctx, release, kubernetesPackages...)
	if err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Installing kubelet, kubeadm and kubectl %s, and crictl.", release))
	if err := s.apt(ctx, "install --allow-downgrades "+strings.Join(pinned, " ")+" "+criTools); err != nil {
		return err
	}
	if err := s.hold(ctx, kubernetesPackages...); err != nil {
		return err
	}
	if err := s.enable(ctx, "kubelet"); err != nil {
		return err
	}
	return s.checkHeldAt(ctx, release, kubernetesPackages...)
}

// useKubernetesRepo points apt at the Kubernetes repository of want's minor version, replacing another version's and
// keeping a backup, and returns the release want names: itself, or for a minor version, its newest patch release.
func (s *stageChanges) useKubernetesRepo(ctx context.Context, want string) (string, error) {
	version := minorOf(want)
	repo := kubernetesRepo(version)
	if _, configured, err := s.read(ctx, "grep -rqs "+remote.Quote("pkgs.k8s.io/core:/stable:/v"+version+"/deb")+" /etc/apt/sources.list /etc/apt/sources.list.d"); err != nil {
		return "", err
	} else if configured {
		s.log(runlog.Info, fmt.Sprintf("The Kubernetes %s apt repository is set up already.", version))
	} else {
		if err := s.ensure(ctx, "ca-certificates", "curl"); err != nil {
			return "", err
		}
		s.log(runlog.Info, fmt.Sprintf("Adding the Kubernetes %s apt repository.", version))
		key, err := s.fetch(ctx, repo+"Release.key")
		if err != nil {
			return "", err
		}
		if err := s.makeDirs(ctx, "/etc/apt/keyrings"); err != nil {
			return "", err
		}
		if err := s.write(ctx, kubernetesKey, key, false); err != nil {
			return "", err
		}
		// The repository of another version, as an earlier install leaves it, is replaced, keeping a backup
		if err := s.write(ctx, kubernetesSources, "deb [signed-by="+kubernetesKey+"] "+repo+" /\n", true); err != nil {
			return "", err
		}
	}

	if err := s.change(ctx, apt.Get+" update", ""); err != nil {
		return "", err
	}
	if want != version {
		return want, nil
	}
	return s.newestRelease(ctx, version)
}

// checkHeldAt reads back the version each of names reports, rather than assume it, and fails unless it's the release.
func (s *stageChanges) checkHeldAt(ctx context.Context, release string, names ...string) error {
	var reported []string
	for _, name := range names {
		out, _, err := s.read(ctx, versionCommands[name])
		if err != nil {
			return err
		}
		reported = append(reported, versionIn(out))
	}
	all, are, report := "", "is", "reports"
	if len(names) > 1 {
		all, are, report = " all", "are", "report"
	}
	for _, v := range reported {
		if v != "v"+release {
			return fmt.Errorf("%s should%s be at Kubernetes %s, but %s %s", prose.JoinAnd(names), all, release, report, prose.JoinAnd(reported))
		}
	}
	s.log(runlog.Info, fmt.Sprintf("%s %s at v%s, held there.", prose.JoinAnd(names), are, release))
	return nil
}

// kubernetesRepo is the URL of Kubernetes' apt repository for a minor version, like 1.37.
func kubernetesRepo(minor string) string {
	return "https://pkgs.k8s.io/core:/stable:/v" + minor + "/deb/"
}

// minorOf is a release's minor version, like 1.37 for 1.37.3.
func minorOf(release string) string {
	parts := strings.SplitN(release, ".", 3)
	if len(parts) < 2 {
		return release
	}
	return parts[0] + "." + parts[1]
}

// pinned names each of the Kubernetes packages at the release, as apt-get install takes it, with the revision its
// repository gives that release, like kubelet=1.37.3-1.1.
func (s *stageChanges) pinned(ctx context.Context, release string, packages ...string) ([]string, error) {
	var pinned []string
	for _, pkg := range packages {
		version, err := s.offered(ctx, pkg, release+"-")
		if err != nil {
			return nil, err
		}
		if version == "" {
			return nil, fmt.Errorf("Kubernetes' apt repository has no %s %s", pkg, release)
		}
		pinned = append(pinned, pkg+"="+version)
	}
	return pinned, nil
}

// newestRelease is the newest patch release of a minor version, like 1.37.3 for 1.37, that the repository has.
func (s *stageChanges) newestRelease(ctx context.Context, version string) (string, error) {
	newest, err := s.offered(ctx, kubernetesPackages[0], version+".")
	if err != nil {
		return "", err
	}
	if newest == "" {
		return "", fmt.Errorf("Kubernetes' apt repository has no %s %s", kubernetesPackages[0], version)
	}
	release, _, _ := strings.Cut(newest, "-")
	return release, nil
}

// offered is the newest version of the package the repository offers that starts with prefix, as apt-cache madison lists
// them, newest first, like "kubelet | 1.37.3-1.1 | <repository>", or empty when it offers none.
func (s *stageChanges) offered(ctx context.Context, pkg, prefix string) (string, error) {
	out, _, err := s.read(ctx, "apt-cache madison "+pkg)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) >= 2 && strings.HasPrefix(strings.TrimSpace(fields[1]), prefix) {
			return strings.TrimSpace(fields[1]), nil
		}
	}
	return "", nil
}

// versionIn is the first version, like v1.37.3, in what a command printed, or "nothing" if there's none.
func versionIn(out string) string {
	for _, word := range strings.Fields(out) {
		if v, ok := strings.CutPrefix(word, "v"); ok && strings.Count(v, ".") == 2 {
			return word
		}
	}
	return "nothing"
}

// hold holds those of names that aren't held, recording each with its version.
func (s *stageChanges) hold(ctx context.Context, names ...string) error {
	held, _, err := s.read(ctx, "apt-mark showhold")
	if err != nil {
		return err
	}
	installed, err := s.packages(ctx)
	if err != nil {
		return err
	}
	var hold []string
	for _, name := range names {
		if !strings.Contains("\n"+held+"\n", "\n"+name+"\n") {
			hold = append(hold, name)
		}
	}
	if len(hold) == 0 {
		return nil
	}
	if err := s.change(ctx, apt.WaitForLock("apt-mark hold "+strings.Join(hold, " ")), ""); err != nil {
		return err
	}
	for _, name := range hold {
		s.changes = append(s.changes, Change{Kind: ChangePackageHeld, Name: name, Value: installed[name]})
	}
	return nil
}
