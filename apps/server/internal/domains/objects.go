package domains

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
)

// kind is one of the kinds of object a domain is made of.
type kind struct {
	schema.GroupVersionResource
	name string
	// namespace is where they are: Velrod's own, or empty where projects' are too
	namespace string
}

const gatewayAPI = "gateway.networking.k8s.io"

var (
	certificates = kind{schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}, "Certificate", gateway.Namespace}
	listenerSets = kind{schema.GroupVersionResource{Group: gatewayAPI, Version: "v1", Resource: "listenersets"}, "ListenerSet", gateway.Namespace}
	policies     = kind{schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}, "NetworkPolicy", metav1.NamespaceAll}
	httpRoutes   = kind{schema.GroupVersionResource{Group: gatewayAPI, Version: "v1", Resource: "httproutes"}, "HTTPRoute", metav1.NamespaceAll}
	// kinds are all of them, in the order they build on each other
	kinds = []kind{certificates, listenerSets, policies, httpRoutes}
)

// What cert-manager makes for a Certificate: the key it's served with, and what Let's Encrypt has it prove
var (
	secrets    = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	challenges = schema.GroupVersionResource{Group: "acme.cert-manager.io", Version: "v1", Resource: "challenges"}
)

// hashAnnotation is a hash of an object as Velrod applied it, which tells when a newer Velrod would have it otherwise
const hashAnnotation = "velrod.dev/hash"

// wanted is a domain as its cluster should have it.
type wanted struct {
	id                   uuid.UUID
	project, environment uuid.UUID
	hostname             string
	certificate          Certificate
	// namespace is its project's, and service the Kubernetes Service there it leads to, at port, 0 until its service has one
	namespace, service string
	port               int
	// selector is the label of its service's replicas, by the service's ID
	selector uuid.UUID
	// certify is whether to ask for its certificate: Let's Encrypt gives none before the name leads to the cluster
	certify bool
	// changed is when someone last changed it
	changed time.Time
}

// key names an object of a kind.
type key struct {
	kind            kind
	namespace, name string
}

// objects are domains' objects, each named by its domain's hostname.
type objects map[key]*unstructured.Unstructured

// object is an object's metadata and spec.
type object = map[string]any

// render is the domain's objects. In Velrod's namespace, where no project reaches: its
// Certificate, whose key goes in a Secret there; its listener, which only its project's routes may use; and a redirect from
// HTTP, which Let's Encrypt's checks go before. In its project's: the route to its service, and what lets Envoy in to its
// replicas. Each domain's objects are its own, so one comes, goes or fails with no other touched.
func render(w wanted, cluster uuid.UUID) objects {
	out := objects{}
	add := func(k kind, namespace string, spec object) {
		o := &unstructured.Unstructured{Object: object{"spec": spec}}
		o.SetAPIVersion(k.GroupVersion().String())
		o.SetKind(k.name)
		o.SetNamespace(namespace)
		o.SetName(w.hostname)
		o.SetLabels(map[string]string{"app.kubernetes.io/managed-by": "velrod", "velrod.dev/project": w.project.String(),
			"velrod.dev/environment": w.environment.String(), gateway.DomainLabel: w.id.String()})
		o.SetAnnotations(map[string]string{hashAnnotation: hash(o)})
		out[key{k, namespace, w.hostname}] = o
	}
	if w.certify {
		add(certificates, gateway.Namespace, object{
			"secretName": w.hostname, "secretTemplate": object{"labels": object{gateway.DomainLabel: w.id.String()}}, "dnsNames": []any{w.hostname}, "revisionHistoryLimit": int64(1),
			"privateKey": object{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
			"issuerRef":  object{"group": "cert-manager.io", "kind": "Issuer", "name": issuers[w.certificate]},
		})
		add(listenerSets, gateway.Namespace, object{
			"parentRef": object{"group": gatewayAPI, "kind": "Gateway", "name": "velrod"},
			"listeners": []any{object{
				"name": "https", "hostname": w.hostname, "port": int64(443), "protocol": "HTTPS",
				"tls": object{"mode": "Terminate", "certificateRefs": []any{object{"group": "", "kind": "Secret", "name": w.hostname}}},
				"allowedRoutes": object{"namespaces": object{"from": "Selector",
					"selector": object{"matchLabels": object{"kubernetes.io/metadata.name": w.namespace}}}},
			}},
		})
	}
	add(httpRoutes, gateway.Namespace, object{
		"parentRefs": []any{object{"group": gatewayAPI, "kind": "Gateway", "name": "velrod", "sectionName": "http"}},
		"hostnames":  []any{w.hostname},
		"rules": []any{object{"filters": []any{
			object{"type": "RequestRedirect", "requestRedirect": object{"scheme": "https", "statusCode": int64(301)}},
			object{"type": "ResponseHeaderModifier", "responseHeaderModifier": object{"set": []any{object{"name": clusterHeader, "value": cluster.String()}}}},
		}}},
	})
	if w.port == 0 {
		return out
	}
	add(httpRoutes, w.namespace, object{
		"parentRefs": []any{object{"group": gatewayAPI, "kind": "ListenerSet", "namespace": gateway.Namespace, "name": w.hostname, "sectionName": "https"}},
		"hostnames":  []any{w.hostname},
		// One rule, since Envoy drops a few requests as rules move
		"rules": []any{object{"backendRefs": []any{object{"group": "", "kind": "Service", "name": w.service, "port": int64(w.port)}}}},
	})
	// Envoy sends on only what routes say, so on any port
	add(policies, w.namespace, object{
		"podSelector": object{"matchLabels": object{"velrod.dev/service": w.selector.String()}},
		"policyTypes": []any{"Ingress"},
		"ingress": []any{object{"from": []any{object{
			"namespaceSelector": object{"matchLabels": object{"kubernetes.io/metadata.name": gateway.Namespace}},
			"podSelector":       object{"matchLabels": object{"gateway.envoyproxy.io/owning-gateway-name": "velrod"}},
		}}}},
	})
	return out
}

// current is whether the cluster has o as Velrod last applied it, and no one has changed what it says since.
func current(o, had *unstructured.Unstructured) bool {
	return had != nil && had.GetAnnotations()[hashAnnotation] == o.GetAnnotations()[hashAnnotation] && holds(had.Object["spec"], o.Object["spec"])
}

// holds is whether have is as want says, whatever else it has, as what the API server fills in.
func holds(have, want any) bool {
	switch want := want.(type) {
	case object:
		have, ok := have.(object)
		for k, v := range want {
			ok = ok && holds(have[k], v)
		}
		return ok
	case []any:
		have, ok := have.([]any)
		return ok && slices.EqualFunc(have, want, holds)
	}
	return have == want
}

func hash(o *unstructured.Unstructured) string {
	out, _ := json.Marshal(o.Object)
	sum := sha256.Sum256(out)
	return hex.EncodeToString(sum[:8])
}

// byOrder has a domain's objects applied in the order they build on each other.
func byOrder(a, b key) int {
	return cmp.Or(cmp.Compare(a.name, b.name), slices.Index(kinds, a.kind)-slices.Index(kinds, b.kind), cmp.Compare(a.namespace, b.namespace))
}
