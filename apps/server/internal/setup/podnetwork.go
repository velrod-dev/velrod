package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

const (
	// Flannel's project, whose releases each carry the manifest its README applies
	// (github.com/flannel-io/flannel, checked 2026-12-06)
	flannelRepo = "flannel-io/flannel"
	// The Pod network in the manifest's net-conf.json, which the cluster's replaces, as the README says to
	flannelNetwork = `"Network": "10.244.0.0/16"`
)

// networkTimeout is how long the node and CoreDNS have to turn ready once the Pod network is applied, which takes
// pulling its images; a test shortens it
var networkTimeout = 5 * time.Minute

// installPodNetwork installs the cluster's Pod network from the control plane, and waits for the node and CoreDNS to
// be ready on it. It returns what it changed, including on failure.
func installPodNetwork(ctx context.Context, conn *node, c clusters.Cluster, n nodes.Node, runID uuid.UUID) ([]Change, error) {
	s := &stageChanges{node: conn, suffix: ".velrod-" + runID.String()[:8]}
	if c.CNI != clusters.CNIFlannel {
		return nil, fmt.Errorf("Velrod can't install %s yet", c.CNI)
	}
	err := s.installFlannel(ctx, c, n)
	return s.changes, err
}

// installFlannel applies the manifest of Flannel's latest release, with the cluster's Pod network in it.
func (s *stageChanges) installFlannel(ctx context.Context, c clusters.Cluster, n nodes.Node) error {
	version, err := s.latestRelease(ctx, flannelRepo)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("https://github.com/%s/releases/download/v%s/kube-flannel.yml", flannelRepo, version)
	manifest, ok, err := s.read(ctx, curl+" "+shellQuote(url))
	if err != nil {
		return err
	}
	if !ok || strings.Count(manifest, flannelNetwork) != 1 {
		return fmt.Errorf("couldn't find the Pod network in Flannel %s's manifest, %s", version, url)
	}
	network := fmt.Sprintf(`"Network": %q`, c.PodNetworkCIDR.String())
	manifest = strings.Replace(manifest, flannelNetwork, network, 1)

	s.log(runlog.Info, fmt.Sprintf("Installing Flannel %s, its latest release, from its manifest, with the cluster's Pod network: %s.", version, network))
	// Recorded first, so whatever it applies is deleted with it
	s.changes = append(s.changes, Change{Kind: ChangePodNetwork, Name: "Flannel", Value: version, Manifest: manifest})
	if err := s.change(ctx, kubectl+" apply -f -", manifest); err != nil {
		return err
	}

	s.log(runlog.Info, fmt.Sprintf("Waiting for %s and CoreDNS to be ready on the Pod network.", n.Name))
	if err := waitFor(ctx, networkTimeout, func() (string, error) { return s.networkNotReady(ctx, n.Name) }); err != nil {
		return fmt.Errorf("the Pod network wasn't ready in time: %w; kubectl -n kube-flannel logs ds/kube-flannel-ds on the node says why", err)
	}
	s.log(runlog.Info, fmt.Sprintf("%s is Ready, and so is CoreDNS, on the Pod network.", n.Name))
	return nil
}

// networkNotReady says what isn't ready on the Pod network yet: the node, then CoreDNS, or nothing once both are.
func (s *stageChanges) networkNotReady(ctx context.Context, name string) (string, error) {
	out, ok, err := s.read(ctx, kubectl+" get --raw "+shellQuote("/api/v1/nodes/"+name))
	if err != nil {
		return "", err
	}
	if !ok {
		return "the API server doesn't answer", nil
	}
	var node podStatus
	if err := json.Unmarshal([]byte(out), &node); err != nil {
		return "", fmt.Errorf("couldn't read %s from the API server: %w", name, err)
	}
	if !node.ready() {
		return name + " isn't Ready", nil
	}

	out, ok, err = s.read(ctx, kubectl+" get --raw "+shellQuote("/api/v1/namespaces/kube-system/pods?labelSelector=k8s-app%3Dkube-dns"))
	if err != nil {
		return "", err
	}
	if !ok {
		return "the API server doesn't answer", nil
	}
	var pods struct {
		Items []podStatus `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &pods); err != nil {
		return "", fmt.Errorf("couldn't read CoreDNS's Pods from the API server: %w", err)
	}
	if len(pods.Items) == 0 {
		return "CoreDNS has no Pods", nil
	}
	for _, p := range pods.Items {
		if !p.ready() {
			return "CoreDNS isn't ready", nil
		}
	}
	return "", nil
}

// podStatus is the conditions of a node or a Pod, as the API server reports them.
type podStatus struct {
	Status struct {
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

func (p podStatus) ready() bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}
