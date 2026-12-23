package domains

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
)

// The kinds a domain is made of
var (
	certificates = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	listenerSets = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "listenersets"}
	httpRoutes   = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	policies     = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}
	challenges   = schema.GroupVersionResource{Group: "acme.cert-manager.io", Version: "v1", Resource: "challenges"}
	secrets      = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

var kinds = map[schema.GroupVersionResource]string{certificates: "Certificate", listenerSets: "ListenerSet", httpRoutes: "HTTPRoute", policies: "NetworkPolicy"}

// hashAnnotation is a hash of an object as Velrod applied it, which tells whether it needs applying again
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
	kind            schema.GroupVersionResource
	namespace, name string
}

// object is an object's metadata and spec.
type object = map[string]any

// render is the domain's objects, each named by its hostname. In Velrod's namespace, where no project reaches: its
// Certificate, whose key goes in a Secret there; its listener, which only its project's routes may use; and a redirect from
// HTTP, which Let's Encrypt's checks go before. In its project's: the route to its service, and what lets Envoy in to its
// replicas. Each domain's objects are its own, so one comes, goes or fails with no other touched.
func render(w wanted, cluster uuid.UUID) map[key]*unstructured.Unstructured {
	out := map[key]*unstructured.Unstructured{}
	add := func(kind schema.GroupVersionResource, namespace string, spec object) {
		o := &unstructured.Unstructured{Object: object{"spec": spec}}
		o.SetAPIVersion(kind.GroupVersion().String())
		o.SetKind(kinds[kind])
		o.SetNamespace(namespace)
		o.SetName(w.hostname)
		o.SetLabels(map[string]string{"app.kubernetes.io/managed-by": "velrod", "velrod.dev/project": w.project.String(),
			"velrod.dev/environment": w.environment.String(), gateway.DomainLabel: w.id.String()})
		o.SetAnnotations(map[string]string{hashAnnotation: hash(o)})
		out[key{kind, namespace, w.hostname}] = o
	}
	const api = "gateway.networking.k8s.io"
	if w.certify {
		add(certificates, gateway.Namespace, object{
			"secretName": w.hostname, "secretTemplate": object{"labels": object{gateway.DomainLabel: w.id.String()}}, "dnsNames": []any{w.hostname}, "revisionHistoryLimit": int64(1),
			"privateKey": object{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
			"issuerRef":  object{"group": "cert-manager.io", "kind": "Issuer", "name": issuers[w.certificate]},
		})
		add(listenerSets, gateway.Namespace, object{
			"parentRef": object{"group": api, "kind": "Gateway", "name": "velrod"},
			"listeners": []any{object{
				"name": "https", "hostname": w.hostname, "port": int64(443), "protocol": "HTTPS",
				"tls": object{"mode": "Terminate", "certificateRefs": []any{object{"group": "", "kind": "Secret", "name": w.hostname}}},
				"allowedRoutes": object{"namespaces": object{"from": "Selector",
					"selector": object{"matchLabels": object{"kubernetes.io/metadata.name": w.namespace}}}},
			}},
		})
	}
	add(httpRoutes, gateway.Namespace, object{
		"parentRefs": []any{object{"group": api, "kind": "Gateway", "name": "velrod", "sectionName": "http"}},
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
		"parentRefs": []any{object{"group": api, "kind": "ListenerSet", "namespace": gateway.Namespace, "name": w.hostname, "sectionName": "https"}},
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

func hash(o *unstructured.Unstructured) string {
	out, _ := json.Marshal(o.Object)
	sum := sha256.Sum256(out)
	return hex.EncodeToString(sum[:8])
}

// condition is one of an object's conditions, and whether it has it.
func condition(from any, kind string) (status, reason, message string, there bool) {
	list, _, _ := unstructured.NestedSlice(object{"x": from}, "x")
	for _, c := range list {
		if c, ok := c.(object); ok && c["type"] == kind {
			s, _ := c["status"].(string)
			r, _ := c["reason"].(string)
			m, _ := c["message"].(string)
			return s, r, m, true
		}
	}
	return "", "", "", false
}

// field is what's at the path in an object, nil when nothing is. An item of a list is its first.
func field(o any, path ...string) any {
	for _, p := range path {
		if list, ok := o.([]any); ok {
			if len(list) == 0 {
				return nil
			}
			o = list[0]
		}
		m, ok := o.(object)
		if !ok {
			return nil
		}
		o = m[p]
	}
	return o
}

func text(o any, path ...string) string {
	s, _ := field(o, path...).(string)
	return s
}

// byOrder has a domain's objects applied in the order they build on each other.
func byOrder(a, b key) int {
	order := map[schema.GroupVersionResource]int{certificates: 1, listenerSets: 2, policies: 3, httpRoutes: 4}
	return cmp.Or(cmp.Compare(a.name, b.name), order[a.kind]-order[b.kind], cmp.Compare(a.namespace, b.namespace))
}
