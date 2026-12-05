package setup

import (
	"context"
	"fmt"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// The Kubernetes project's apt repository, one per minor version (kubernetes.io/docs/setup/production-environment/
	// tools/kubeadm/install-kubeadm, checked 2026-12-04). Its key is kept armored, as CRI-O's is
	kubernetesKey     = "/etc/apt/keyrings/kubernetes-apt-keyring.asc"
	kubernetesSources = "/etc/apt/sources.list.d/kubernetes.list"
)

// kubernetesPackages are what kubeadm needs on every node: kubeadm itself, the kubelet it sets up, and kubectl
var kubernetesPackages = []string{"kubelet", "kubeadm", "kubectl"}

// crictl talks to whichever runtime the node has, as kubeadm's troubleshooting docs do with it, and removes the images
// a control plane pulled when it's undone. kubeadm no longer brings it
const criTools = "cri-tools"

// installKubernetes installs kubelet, kubeadm and kubectl at the cluster's Kubernetes version, holds them there so
// upgrades leave them to kubeadm, and turns the kubelet on at boot. kubeadm starts it when it sets the node up. It
// installs crictl beside them.
func (s *stageChanges) installKubernetes(ctx context.Context, version string) error {
	repo := "https://pkgs.k8s.io/core:/stable:/v" + version + "/deb/"
	if _, configured, err := s.read(ctx, "grep -rqs "+shellQuote("pkgs.k8s.io/core:/stable:/v"+version+"/deb")+" /etc/apt/sources.list /etc/apt/sources.list.d"); err != nil {
		return err
	} else if configured {
		s.log(runlog.Info, fmt.Sprintf("The Kubernetes %s apt repository is set up already.", version))
	} else {
		if err := s.ensure(ctx, "ca-certificates", "curl"); err != nil {
			return err
		}
		s.log(runlog.Info, fmt.Sprintf("Adding the Kubernetes %s apt repository.", version))
		key, err := s.fetch(ctx, repo+"Release.key")
		if err != nil {
			return err
		}
		if err := s.change(ctx, "install -m 0755 -d /etc/apt/keyrings", ""); err != nil {
			return err
		}
		if err := s.write(ctx, kubernetesKey, key, false); err != nil {
			return err
		}
		// The repository of another version, as an earlier install leaves it, is replaced, keeping a backup
		if err := s.write(ctx, kubernetesSources, "deb [signed-by="+kubernetesKey+"] "+repo+" /\n", true); err != nil {
			return err
		}
	}

	s.log(runlog.Info, fmt.Sprintf("Installing kubelet, kubeadm and kubectl %s, and crictl.", version))
	if err := s.change(ctx, aptGet+" update", ""); err != nil {
		return err
	}
	if err := s.apt(ctx, "install "+strings.Join(kubernetesPackages, " ")+" "+criTools); err != nil {
		return err
	}
	if err := s.hold(ctx, kubernetesPackages...); err != nil {
		return err
	}
	if err := s.enable(ctx, "kubelet"); err != nil {
		return err
	}

	// The versions they report, which must be the cluster's, read back rather than assumed
	var reported []string
	for _, cmd := range []string{"kubelet --version", "kubeadm version -o short", "kubectl version --client"} {
		out, _, err := s.read(ctx, cmd)
		if err != nil {
			return err
		}
		reported = append(reported, versionIn(out))
	}
	if !strings.HasPrefix(reported[0], "v"+version+".") || reported[1] != reported[0] || reported[2] != reported[0] {
		return fmt.Errorf("kubelet, kubeadm and kubectl should all be at Kubernetes %s, but report %s", version, joinAnd(reported))
	}
	s.log(runlog.Info, fmt.Sprintf("kubelet, kubeadm and kubectl are at %s, held there.", reported[0]))
	return nil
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
	if err := s.change(ctx, "apt-mark hold "+strings.Join(hold, " "), ""); err != nil {
		return err
	}
	for _, name := range hold {
		s.changes = append(s.changes, Change{Kind: ChangePackageHeld, Name: name, Value: installed[name]})
	}
	return nil
}
