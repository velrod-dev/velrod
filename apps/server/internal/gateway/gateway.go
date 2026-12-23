// Package gateway is how public traffic reaches a cluster's services: what Velrod puts there for it, Envoy Gateway,
// which serves it, cert-manager, which gets its certificates, and one Gateway of Velrod's own, and whether a cluster
// can take them. Package setup puts them there, and takes them out.
package gateway

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
)

const (
	// Namespace is Velrod's own in a cluster, which holds everything of the gateway's
	Namespace = "velrod-system"
	// Workload is the DaemonSet of the Envoys that serve public traffic, and their Service
	Workload = "velrod-gateway"
	// NodeLabel is on the nodes public traffic comes in through
	NodeLabel = "velrod.dev/gateway"
	// AddOnLabel, as gateway, is on every object that goes when public traffic is turned off
	AddOnLabel = "velrod.dev/add-on"
	// PublicIssuer is Let's Encrypt's, in cert-manager, for names the internet reaches
	PublicIssuer = "velrod-public"
	// PrivateIssuer is the cluster's own authority's, for names only one's own network reaches, whose certificate is in the
	// Secret Authority
	PrivateIssuer = "velrod-private"
	Authority     = "velrod-authority"
	// DomainLabel is the ID of the domain an object is there for, on every object that goes with it
	DomainLabel = "velrod.dev/domain"
)

// Release is one of the projects Velrod installs, at the version this Velrod was tested with. Its charts are pinned by
// digest and its manifest by checksum, so what's installed is what was tested.
type Release struct {
	Name    string
	Version string
	// types are the kinds of objects it brings, by their full names, which go with it, whoever made them
	types string
	// controller is the name GatewayClasses ask for it by, as other projects' Gateways may, empty when none can
	controller string
}

// The versions go together, as Envoy Gateway's compatibility matrix has them: 1.10 is built on Gateway API 1.6.1 and
// tested on Kubernetes 1.34 to 1.37, and cert-manager 1.22 on the same (gateway.envoyproxy.io/news/releases/matrix,
// cert-manager.io/docs/releases, checked 2026-12-23).
var (
	GatewayAPI   = Release{"Gateway API", "1.6.1", full("gateway.networking.k8s.io", "gatewayclasses gateways listenersets httproutes grpcroutes tlsroutes tcproutes udproutes backendtlspolicies referencegrants"), ""}
	CertManager  = Release{"cert-manager", "1.22.0", full("cert-manager.io", "certificates certificaterequests issuers clusterissuers"), ""}
	EnvoyGateway = Release{"Envoy Gateway", "1.10.1", full("gateway.envoyproxy.io", "envoyproxies backendtrafficpolicies clienttrafficpolicies securitypolicies envoyextensionpolicies envoypatchpolicies backends httproutefilters"), "gateway.envoyproxy.io/gatewayclass-controller"}
	// Releases are those three, in the order they go in
	Releases = []Release{GatewayAPI, CertManager, EnvoyGateway}
)

// full are the types' names with their group, as another project's types can have the same names without it.
func full(group, types string) string {
	return strings.ReplaceAll(types, " ", "."+group+" ") + "." + group
}

const (
	// OldestKubernetes and NewestKubernetes are the minor versions both support
	OldestKubernetes = "1.34"
	NewestKubernetes = "1.37"
	// OldestGatewayAPI is the first whose standard channel has ListenerSets, which bring each project's domains
	OldestGatewayAPI = "1.5.0"
	// OldestCertManager is the first whose Gateway API support is stable
	OldestCertManager = "1.15.0"
)

const (
	// GatewayAPIManifest is the Gateway API's standard channel, and GatewayAPISum its SHA-256
	GatewayAPIManifest = "https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.6.1/standard-install.yaml"
	GatewayAPISum      = "24d931f22abd8e40c973264319ead7cfa09d0fb7716b7ab1ee2ff174cb063a73"

	CertManagerChart      = "oci://quay.io/jetstack/charts/cert-manager@sha256:dbc23aaa355e78f3c7e0d4d0fdeb677935bcd5d999b02675d05ee57a7c134016"
	EnvoyGatewayChart     = "oci://docker.io/envoyproxy/gateway-helm@sha256:5f9c690878489c3560d841a73a9d1228ed6616bbb4e40844aee9a853e0fdee9a"
	EnvoyGatewayCRDsChart = "oci://docker.io/envoyproxy/gateway-crds-helm@sha256:731e9ac1052f7b7fd59b3a580344f2b805301f7a1ba152dedef0fb10902fff99"
)

// CertManagerValues are cert-manager's chart's: in Velrod's namespace, with its Gateway API support on, which
// Let's Encrypt's checks come through, and quick to move off a node that's gone.
const CertManagerValues = `global:
  priorityClassName: system-cluster-critical
  leaderElection: {namespace: ` + Namespace + `}
  commonLabels: {` + AddOnLabel + `: gateway}
crds: {enabled: true, keep: false}
config:
  gatewayAPI: {enabled: true}
startupapicheck: {enabled: false}
tolerations: &tolerations` + tolerations + `webhook: {tolerations: *tolerations}
cainjector: {tolerations: *tolerations}
`

// tolerations let a workload run on the control plane too, and move off a node that's gone within half a minute rather
// than five
const tolerations = `
  - {key: node-role.kubernetes.io/control-plane, operator: Exists, effect: NoSchedule}
  - {key: node.kubernetes.io/unreachable, operator: Exists, effect: NoExecute, tolerationSeconds: 30}
  - {key: node.kubernetes.io/not-ready, operator: Exists, effect: NoExecute, tolerationSeconds: 30}
`

// EnvoyGatewayCRDsValues leave the Gateway API's own out, which come from its release.
const EnvoyGatewayCRDsValues = `crds:
  gatewayAPI: {enabled: false}
  envoyGateway: {enabled: true}
`

// EnvoyGatewayValues are Envoy Gateway's chart's, for a cluster with that many nodes for its controller: two of it, on
// different nodes, where there are two, as the Envoys learn of nothing while there's none.
func EnvoyGatewayValues(nodes int) string {
	return fmt.Sprintf(`crds: {enabled: false}
commonLabels: {%s: gateway}
topologyInjector: {enabled: false}
podDisruptionBudget: {minAvailable: null, maxUnavailable: 1}
deployment:
  replicas: %d
  priorityClassName: system-cluster-critical
  pod:
    topologySpreadConstraints:
      - maxSkew: 1
        topologyKey: kubernetes.io/hostname
        whenUnsatisfiable: ScheduleAnyway
        labelSelector: {matchLabels: {control-plane: envoy-gateway}}
        matchLabelKeys: [pod-template-hash]
    tolerations: &tolerations%scertgen: {job: {tolerations: *tolerations}}
`, AddOnLabel, min(max(nodes, 1), 2), strings.ReplaceAll(tolerations, "\n  - ", "\n      - "))
}

// NamespaceTaken says why Velrod leaves a cluster alone that has a namespace of that name already: it would be deleted
// with everything in it when public traffic is turned off.
const NamespaceTaken = "The cluster has a namespace " + Namespace + " that Velrod didn't make, and Velrod needs one of that name for itself. " +
	"Move what's in it to another, and delete it first."

// NamespaceManifest is Velrod's namespace, whose Pods Pod Security keeps to the baseline profile. It isn't labelled as
// managed by Velrod, which projects' namespaces are and Velrod's policy over their workloads goes by.
const NamespaceManifest = `apiVersion: v1
kind: Namespace
metadata:
  name: ` + Namespace + `
  labels:
    ` + AddOnLabel + `: gateway
    pod-security.kubernetes.io/enforce: baseline
`

// Manifest is Velrod's own objects, which need the rest there first.
//
//go:embed gateway.yaml
var Manifest string

// Revision names what this Velrod puts on a cluster, so it can tell a cluster whose gateway an older one put there.
var Revision = revision()

func revision() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{GatewayAPISum, CertManagerChart, CertManagerValues, EnvoyGatewayChart, EnvoyGatewayCRDsChart,
		EnvoyGatewayCRDsValues, EnvoyGatewayValues(2), NamespaceManifest, Manifest}, "\n")))
	return hex.EncodeToString(sum[:6])
}

// Status is a patch with the status Velrod gives the Envoys' Service, as a load balancer's controller does: the nodes'
// addresses, which kube-proxy then sends on to the Envoy on the node they're on. With a resource version, it's for that
// version of the Service alone.
func Status(addresses []netip.Addr, version string) string {
	ingress := make([]string, len(addresses))
	for i, a := range addresses {
		ingress[i] = fmt.Sprintf(`{"ip":%q,"ipMode":"VIP"}`, a)
	}
	only := ""
	if version != "" {
		only = fmt.Sprintf(`"metadata":{"resourceVersion":%q},`, version)
	}
	return `{` + only + `"status":{"loadBalancer":{"ingress":[` + strings.Join(ingress, ",") + `]}}}`
}
