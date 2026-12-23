package domains

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
)

// State is how a domain is in its cluster, as Velrod last read it.
type State struct {
	// Certified is whether it has a certificate, that lasts until ExpiresAt, and Issuing why it doesn't yet. Failed is
	// whether getting one failed, which cert-manager tries again
	Certified bool       `json:"certified"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Issuing   string     `json:"issuing,omitempty"`
	Failed    bool       `json:"failed,omitempty"`
	// Routed is whether requests for it get to its service, and Refused why the cluster doesn't take what's to do that
	Routed  bool   `json:"routed"`
	Refused string `json:"refused,omitempty"`
}

// waits is whether it has no certificate, with nothing wrong yet.
func (s State) waits() bool { return !s.Certified && !s.Failed }

// What the cluster says of a domain's objects, as far as it tells how the domain is
type (
	certificateSaid struct {
		Status struct {
			Conditions []metav1.Condition `json:"conditions"`
			NotAfter   *metav1.Time       `json:"notAfter"`
		} `json:"status"`
	}
	// listenersSaid is of a ListenerSet, by listener, and parentsSaid of a route, by what it's attached to: one of each
	listenersSaid struct {
		Status struct {
			Listeners []conditions `json:"listeners"`
		} `json:"status"`
	}
	parentsSaid struct {
		Status struct {
			Parents []conditions `json:"parents"`
		} `json:"status"`
	}
	conditions struct {
		Conditions []metav1.Condition `json:"conditions"`
	}
	challengeSaid struct {
		Spec struct {
			DNSName string `json:"dnsName"`
		} `json:"spec"`
		Status struct {
			Reason string `json:"reason"`
		} `json:"status"`
	}
)

// of is the only one's condition of the type, empty while nothing's said of it.
func of(list []conditions, kind string) metav1.Condition {
	if len(list) > 0 {
		if c := meta.FindStatusCondition(list[0].Conditions, kind); c != nil {
			return *c
		}
	}
	return metav1.Condition{}
}

// read reads the domain's object of the kind into said, which stays empty when the cluster has none.
func (have objects) read(w wanted, k kind, namespace string, said any) error {
	o := have[key{k, namespace, w.hostname}]
	if o == nil || o.GetLabels()[gateway.DomainLabel] != w.id.String() {
		return nil
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, said)
}

// statesOf reads how each domain is from its objects, as the cluster had them, and why it refused any.
func statesOf(ctx context.Context, c dynamic.Interface, list []wanted, have objects, refused map[key]string) ([]State, error) {
	why := map[string]string{}
	for id := range refused {
		why[id.name] = refused[id]
	}
	states := make([]State, len(list))
	for i, w := range list {
		st, err := stateOf(w, have)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", w.hostname, err)
		}
		if why[w.hostname] != "" {
			st.Refused = why[w.hostname]
		}
		states[i] = st
	}
	if !slices.ContainsFunc(states, State.waits) {
		return states, nil
	}
	found, err := c.Resource(challenges).Namespace(gateway.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list challenges: %w", err)
	}
	for _, o := range found.Items {
		var said challengeSaid
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &said); err != nil {
			return nil, fmt.Errorf("read challenge %s: %w", o.GetName(), err)
		}
		if i := slices.IndexFunc(list, func(w wanted) bool { return w.hostname == said.Spec.DNSName }); i >= 0 && states[i].waits() {
			states[i].Issuing = challengeWaits(said.Status.Reason)
		}
	}
	return states, nil
}

// stateOf reads how the domain is from its objects.
func stateOf(w wanted, have objects) (st State, err error) {
	var certificate certificateSaid
	if err := have.read(w, certificates, gateway.Namespace, &certificate); err != nil {
		return st, err
	}
	var listener listenersSaid
	if err := have.read(w, listenerSets, gateway.Namespace, &listener); err != nil {
		return st, err
	}
	var route parentsSaid
	if err := have.read(w, httpRoutes, w.namespace, &route); err != nil {
		return st, err
	}

	// One that's being renewed is Ready with the last
	st.Certified = meta.IsStatusConditionTrue(certificate.Status.Conditions, "Ready")
	if t := certificate.Status.NotAfter; t != nil {
		st.ExpiresAt = new(t.UTC())
	}
	if c := meta.FindStatusCondition(certificate.Status.Conditions, "Issuing"); c != nil && !st.Certified && c.Status == metav1.ConditionFalse && c.Reason == "Failed" {
		st.Failed, st.Issuing = true, issuanceFailed(c.Message)
	}

	programmed := of(listener.Status.Listeners, "Programmed")
	accepted, resolved := of(route.Status.Parents, "Accepted"), of(route.Status.Parents, "ResolvedRefs")
	listens := programmed.Status == metav1.ConditionTrue
	st.Routed = listens && accepted.Status == metav1.ConditionTrue && resolved.Status == metav1.ConditionTrue
	switch {
	case of(listener.Status.Listeners, "Conflicted").Status == metav1.ConditionTrue:
		st.Refused = "Something else in the cluster listens for it: " + prose.EndSentence(programmed.Message)
	case !st.Certified || !listens:
		// Until its listener is there, a route is refused for that alone
	case accepted.Status == metav1.ConditionFalse:
		st.Refused = "The cluster doesn't take its route: " + prose.EndSentence(accepted.Message)
	case resolved.Status == metav1.ConditionFalse:
		st.Refused = "The cluster doesn't take its route: " + prose.EndSentence(resolved.Message)
	}
	return st, nil
}

// issuanceFailed is why cert-manager got no certificate, without how it says so.
func issuanceFailed(why string) string {
	for _, before := range []string{" state: ", "to become ready: ", "will be retried: "} {
		if _, after, ok := strings.Cut(why, before); ok {
			return after
		}
	}
	return why
}

// challengeWaits says what Let's Encrypt's check waits for, from why cert-manager says it does: it asks for the check only
// once what Let's Encrypt will ask for answers from inside the cluster.
func challengeWaits(reason string) string {
	switch {
	case strings.Contains(reason, "no such host"):
		return "The cluster doesn't find its DNS record yet. That can take a while after the record is added."
	case strings.Contains(reason, "wrong status code"), strings.Contains(reason, "did not get expected response"):
		return "Requests for it on port 80 don't get the answer to Let's Encrypt's check yet."
	case strings.Contains(reason, "failed to perform self check"):
		return "Requests for it on port 80 don't get to the cluster yet, which Let's Encrypt's check needs."
	}
	return "Let's Encrypt checks that it leads to the cluster."
}
