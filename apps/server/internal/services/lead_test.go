package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
)

// leads records the ports a service's domains were led to, in order, and fails the first tries when told to.
type leads struct {
	ports []int
	fails int
	// refuses is a port its cluster doesn't take, and refused how often it was asked to
	refuses, refused int
	// asked is told of each port they're led to, before they are
	asked func(port int)
}

func (l *leads) Lead(_ context.Context, _ dynamic.Interface, _ domains.Service, port int) error {
	if l.asked != nil {
		l.asked(port)
	}
	if l.fails > 0 {
		l.fails--
		return errors.New("the cluster didn't answer")
	}
	if port != 0 && port == l.refuses {
		l.refused++
		return &domains.RefusedError{Hostname: "shop.test", Reason: "Kubernetes refused its HTTPRoute: a policy says no."}
	}
	l.ports = append(l.ports, port)
	return nil
}

// nowhere is the lead of a rollout whose service has no domains.
func nowhere(context.Context) error { return nil }

// Visitors of the service's domains go to a release once half its replicas are ready, while the ones before are still there,
// and to one that's done whatever its Pods say for a moment. What fails is tried again
func TestRolloutLeads(t *testing.T) {
	up := func(name string, number int, ready bool) *corev1.Pod {
		p := replica(name, number, "w-1")
		if ready {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}
		return p
	}
	rolling, done := appsv1.DeploymentStatus{Replicas: 4, UpdatedReplicas: 2, AvailableReplicas: 3}, appsv1.DeploymentStatus{Replicas: 3, UpdatedReplicas: 3, AvailableReplicas: 3}
	for _, c := range []struct {
		name     string
		replicas int32
		status   appsv1.DeploymentStatus
		pods     []runtime.Object
		want     bool
	}{
		{"none ready", 3, rolling, []runtime.Object{up("old-1", 1, true), up("old-2", 1, true), up("new-1", 2, false)}, false},
		{"one of three", 3, rolling, []runtime.Object{up("old-1", 1, true), up("new-1", 2, true)}, false},
		{"two of three", 3, rolling, []runtime.Object{up("old-1", 1, true), up("new-1", 2, true), up("new-2", 2, true)}, true},
		{"the only one", 1, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1}, []runtime.Object{up("old-1", 1, true), up("new-1", 2, true)}, true},
		{"done, with its Pods not ready for a moment", 3, done, []runtime.Object{up("new-1", 2, false)}, true},
		{"stopped", 0, appsv1.DeploymentStatus{}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := newRollout(append(c.pods, deploymentAt(c.replicas, c.status))...)
			led, fails := 0, 1
			r.lead = func(context.Context) error {
				if fails > 0 {
					fails--
					return errors.New("no answer")
				}
				led++
				return nil
			}
			if finished, err := r.check(t.Context()); c.want && (err == nil || finished) || !c.want && err != nil {
				t.Errorf("as it fails: %v, %v", finished, err)
			}
			for range 3 {
				if _, err := r.check(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if (led == 1) != c.want || led > 1 {
				t.Errorf("led there %d times", led)
			}
		})
	}
}

// A service's domains follow its main port: to each release that goes live, back to the last when one fails, and nowhere once
// what a cancelled first release applied is gone
func TestDomainsFollowTheMainPort(t *testing.T) {
	on := func(ports ...int) Settings {
		s := web("nginx:1.29")
		s.Ports = nil
		for _, p := range ports {
			s.Ports = append(s.Ports, Port{Number: p})
		}
		return s
	}
	l := newLab(t, on(80))
	deploy := func(ports ...int) uuid.UUID {
		t.Helper()
		id := l.change(t, on(ports...))
		if err := l.d.deploy(l.ctx, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	l.leads.fails = 2
	l.release(t, deploy(80), ReleaseLive)
	l.release(t, deploy(8080, 9001), ReleaseLive)
	l.release(t, deploy(), ReleaseLive)
	if !slices.Equal(l.leads.ports, []int{80, 8080, 0}) {
		t.Errorf("led to %v", l.leads.ports)
	}
	l.release(t, deploy(8080), ReleaseLive)
	l.stuck, l.leads.ports = []string{"5"}, nil
	l.release(t, deploy(3000), ReleaseFailed)
	if len(l.leads.ports) == 0 || l.leads.ports[len(l.leads.ports)-1] != 8080 {
		t.Errorf("after one failed: %v", l.leads.ports)
	}

	// Nor does one its cluster won't send them to stay, which says why
	l.stuck, l.leads.ports, l.leads.refuses = nil, nil, 4000
	if rel := l.release(t, deploy(4000), ReleaseFailed); !strings.Contains(rel.Reason, "Visitors of shop.test can't be sent to the release. Kubernetes refused its HTTPRoute") {
		t.Errorf("reason %q", rel.Reason)
	}
	if !slices.Equal(l.leads.ports, []int{8080}) || l.leads.refused != 1 {
		t.Errorf("after one its cluster refused %d times: %v", l.leads.refused, l.leads.ports)
	}

	first := newLab(t, on(80))
	id := first.change(t, on(80))
	first.c.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if _, err := first.store.Cancel(first.ctx, id); err != nil {
			t.Error(err)
		}
		return false, nil, nil
	})
	if err := first.d.deploy(first.ctx, id); err != nil {
		t.Fatal(err)
	}
	first.release(t, id, ReleaseCancelled)
	if !slices.Equal(first.leads.ports, []int{0}) {
		t.Errorf("after the first was cancelled: %v", first.leads.ports)
	}
}

// Going back, the port visitors were led to stays open until they're led away from it, and nothing else of the release that
// failed does.
func TestGoingBackKeepsVisitorsPort(t *testing.T) {
	settings := web("nginx:1.29")
	settings.Ports = []Port{{Number: 8080}}
	l := newLab(t, settings)
	open := func() (ports []int32) {
		t.Helper()
		list, err := l.c.CoreV1().Services("").List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range list.Items {
			// Its own, which routes lead to, and not the one that opens ports on nodes
			if s.Spec.Type != corev1.ServiceTypeClusterIP {
				continue
			}
			for _, p := range s.Spec.Ports {
				ports = append(ports, p.Port)
			}
		}
		return ports
	}
	if err := l.d.deploy(l.ctx, l.change(t, settings)); err != nil {
		t.Fatal(err)
	}
	settings.Ports = []Port{{Number: 4000, OnNodes: true}, {Number: 4001, OnNodes: true}}
	v2 := l.change(t, settings)
	var then []int32
	l.leads.asked = func(port int) {
		if port == 4000 {
			// Cancelled as its visitors come to it
			if _, err := l.store.Cancel(l.ctx, v2); err != nil {
				t.Error(err)
			}
			l.stuck = []string{"2"}
		} else {
			then = open()
		}
	}
	if err := l.d.deploy(l.ctx, v2); err != nil {
		t.Fatal(err)
	}
	l.release(t, v2, ReleaseCancelled)
	if !slices.Equal(then, []int32{8080, 4000}) {
		t.Errorf("open as they're led back: %v", then)
	}
	if now := open(); !slices.Equal(now, []int32{8080}) {
		t.Errorf("open in the end: %v", now)
	}
}
