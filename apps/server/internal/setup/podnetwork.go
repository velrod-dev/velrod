package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
	// The Pod network in the manifest's net-conf.json, which the cluster's replaces, as the README says to, and the last
	// of flanneld's arguments, after which one more picks its interface
	// (github.com/flannel-io/flannel/blob/master/Documentation/configuration.md, checked 2026-12-06)
	flannelNetwork       = `"Network": "10.244.0.0/16"`
	flannelSubnetManager = "        - --kube-subnet-mgr"

	// Cilium's project, whose latest release names the version of its chart in its Helm repository, and Helm's, whose
	// releases come from get.helm.sh with their SHA-256 sums (docs.cilium.io/en/stable/installation/k8s-install-helm,
	// helm.sh/docs/intro/install, checked 2026-12-06)
	ciliumRepo  = "cilium/cilium"
	ciliumChart = "https://helm.cilium.io"
	helmRepo    = "helm/helm"
)

// networkTimeout is how long the node and CoreDNS have to turn ready once the Pod network is applied, which takes
// pulling its images; a test shortens it
var networkTimeout = 10 * time.Minute

// installPodNetwork installs the cluster's Pod network from the control plane, and waits for the node and CoreDNS to
// be ready on it. It returns what it changed, including on failure.
func installPodNetwork(ctx context.Context, conn *node, c clusters.Cluster, n nodes.Node, runID uuid.UUID) ([]Change, error) {
	s := &stageChanges{node: conn, suffix: ".velrod-" + runID.String()[:8]}
	var err error
	switch c.CNI {
	case clusters.CNIFlannel:
		err = s.installFlannel(ctx, c, n)
	case clusters.CNICilium:
		err = s.installCilium(ctx, c, n)
	default:
		err = fmt.Errorf("Velrod doesn't know the Pod network %q", c.CNI)
	}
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
	// Flannel talks between nodes from the interface of their default route, unless told another: with the control
	// plane on an internal IP, each node uses the interface it reaches that through
	if cp := controlPlaneOf(c); cp.InternalIP.IsValid() {
		if strings.Count(manifest, flannelSubnetManager) != 1 {
			return fmt.Errorf("couldn't find where Flannel %s's manifest starts flanneld, in %s", version, url)
		}
		manifest = strings.Replace(manifest, flannelSubnetManager, flannelSubnetManager+"\n        - --iface-can-reach="+cp.InternalIP.String(), 1)
	}

	s.log(runlog.Info, fmt.Sprintf("Installing Flannel %s, its latest release, from its manifest, with the cluster's Pod network: %s.", version, network))
	return s.applyPodNetwork(ctx, n, Change{Kind: ChangePodNetwork, Name: "Flannel", Value: version, Manifest: manifest}, "kubectl -n kube-flannel logs ds/kube-flannel-ds")
}

// controlPlaneOf is the cluster's control plane, which it lists first.
func controlPlaneOf(c clusters.Cluster) nodes.Node {
	for _, n := range c.Nodes {
		if n.Role == nodes.RoleControlPlane {
			return n
		}
	}
	return nodes.Node{}
}

// applyPodNetwork applies the Pod network's manifest, recording it first so whatever it applies is deleted with it,
// and waits for the node and CoreDNS to be ready on it. logs says how to see why they aren't.
func (s *stageChanges) applyPodNetwork(ctx context.Context, n nodes.Node, change Change, logs string) error {
	s.changes = append(s.changes, change)
	if err := s.change(ctx, kubectl+" apply -f -", change.Manifest); err != nil {
		return err
	}
	s.log(runlog.Info, fmt.Sprintf("Waiting for %s and CoreDNS to be ready on the Pod network.", n.Name))
	if err := waitFor(ctx, networkTimeout, func() (string, error) { return s.networkNotReady(ctx, n.Name) }); err != nil {
		return fmt.Errorf("the Pod network wasn't ready in time: %w; %s on the node says why", err, logs)
	}
	s.log(runlog.Info, fmt.Sprintf("%s is Ready, and so is CoreDNS, on the Pod network.", n.Name))
	return nil
}

// installCilium renders the chart of Cilium's latest release with Helm's, downloaded for it and removed after, and
// applies what it renders, as Flannel's manifest is. Its values take the Pod network from the cluster and keep private
// keys out of the manifest, which is recorded.
func (s *stageChanges) installCilium(ctx context.Context, c clusters.Cluster, n nodes.Node) error {
	version, err := s.latestRelease(ctx, ciliumRepo)
	if err != nil {
		return err
	}
	helmVersion, err := s.latestRelease(ctx, helmRepo)
	if err != nil {
		return err
	}
	arch, err := s.arch(ctx)
	if err != nil {
		return err
	}
	kubernetes, err := s.kubeadmVersion(ctx)
	if err != nil {
		return err
	}

	// Helm goes in a directory named for the run, removed however the stage ends, with its cache and config in it
	dir := "/var/tmp/" + strings.TrimPrefix(s.suffix, ".")
	if err := s.change(ctx, "install -d -m 0700 "+shellQuote(dir), ""); err != nil {
		return err
	}
	defer func() { _ = s.change(context.WithoutCancel(ctx), "rm -rf "+shellQuote(dir), "") }()
	s.log(runlog.Info, fmt.Sprintf("Downloading Helm %s, its latest release, to render Cilium's chart.", helmVersion))
	name := fmt.Sprintf("helm-v%s-linux-%s.tar.gz", helmVersion, arch)
	archive, err := s.download(ctx, dir, "https://get.helm.sh/"+name)
	if err != nil {
		return err
	}
	if _, err := s.download(ctx, dir, "https://get.helm.sh/"+name+".sha256sum"); err != nil {
		return err
	}
	if err := s.change(ctx, "cd "+shellQuote(dir)+" && sha256sum -c --strict "+shellQuote(name+".sha256sum"), ""); err != nil {
		return err
	}
	if err := s.change(ctx, "tar -xzf "+shellQuote(archive)+" -C "+shellQuote(dir)+" linux-"+arch+"/helm", ""); err != nil {
		return err
	}

	values := ciliumValues(c)
	s.log(runlog.Info, fmt.Sprintf("Installing Cilium %s, its latest release, from its chart, with %s.", version, joinAnd(values)))
	var sets []string
	for _, v := range values {
		sets = append(sets, "--set "+shellQuote(v))
	}
	helm := fmt.Sprintf("HELM_CACHE_HOME=%[1]s/cache HELM_CONFIG_HOME=%[1]s/config HELM_DATA_HOME=%[1]s/data %[1]s/linux-%[2]s/helm", dir, arch)
	manifest, ok, err := s.read(ctx, fmt.Sprintf("%s template cilium cilium --repo %s --version %s --namespace kube-system --kube-version %s %s 2>%s",
		helm, ciliumChart, version, kubernetes, strings.Join(sets, " "), shellQuote(dir+"/helm.log")))
	if err != nil {
		return err
	}
	if !ok || !strings.Contains(manifest, "kind: DaemonSet") {
		why, _, _ := s.read(ctx, "tail -n 1 "+shellQuote(dir+"/helm.log"))
		return fmt.Errorf("Helm couldn't render Cilium %s's chart: %s", version, strings.TrimSpace(why))
	}
	if strings.Contains(manifest, "PRIVATE KEY") {
		return fmt.Errorf("Cilium %s's chart put a private key in its manifest, which Velrod would record", version)
	}
	return s.applyPodNetwork(ctx, n, Change{Kind: ChangePodNetwork, Name: "Cilium", Value: version, Manifest: manifest}, "kubectl -n kube-system logs ds/cilium")
}

// ciliumValues are the chart's values Velrod sets: IPAM from the Pod network each node gets, as the cluster's settings
// promise; Hubble's certificates made in the cluster, rather than by Helm into the manifest; the job that makes them
// allowed on the control plane, as Cilium's own Pods are; and one operator on a cluster of one node, which can't hold
// two apart (docs.cilium.io/en/stable/network/concepts/ipam/kubernetes, checked 2026-12-06).
func ciliumValues(c clusters.Cluster) []string {
	values := []string{"ipam.mode=kubernetes", "hubble.tls.auto.method=cronJob", "certgen.tolerations[0].operator=Exists"}
	if len(c.Nodes) == 1 {
		values = append(values, "operator.replicas=1")
	}
	return values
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

	return s.coreDNSNotReady(ctx, 0)
}

// coreDNSPod is one of CoreDNS's Pods, as the API server reports it.
type coreDNSPod struct {
	podStatus
	Metadata struct {
		Name              string `json:"name"`
		DeletionTimestamp string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
}

// coreDNSPods are CoreDNS's Pods, but for those stopping, or nothing when the API server doesn't answer.
func (n *node) coreDNSPods(ctx context.Context) ([]coreDNSPod, bool, error) {
	out, ok, err := n.read(ctx, kubectl+" get --raw "+shellQuote("/api/v1/namespaces/kube-system/pods?labelSelector=k8s-app%3Dkube-dns"))
	if err != nil || !ok {
		return nil, false, err
	}
	var pods struct {
		Items []coreDNSPod `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &pods); err != nil {
		return nil, false, fmt.Errorf("couldn't read CoreDNS's Pods from the API server: %w", err)
	}
	return slices.DeleteFunc(pods.Items, func(p coreDNSPod) bool { return p.Metadata.DeletionTimestamp != "" }), true, nil
}

// coreDNSNotReady says whether CoreDNS isn't ready yet: with fewer Pods than want, if that's given, or one not ready.
func (n *node) coreDNSNotReady(ctx context.Context, want int) (string, error) {
	pods, ok, err := n.coreDNSPods(ctx)
	if err != nil {
		return "", err
	}
	if !ok {
		return "the API server doesn't answer", nil
	}
	if len(pods) == 0 {
		return "CoreDNS has no Pods", nil
	}
	if len(pods) < want {
		return fmt.Sprintf("CoreDNS has %d of its %d Pods", len(pods), want), nil
	}
	for _, p := range pods {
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
