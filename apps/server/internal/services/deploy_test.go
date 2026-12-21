package services

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

func node(name, arch, kernel string, userNamespaces bool) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
	n.Status.NodeInfo = corev1.NodeSystemInfo{Architecture: arch, KernelVersion: kernel}
	n.Status.RuntimeHandlers = []corev1.NodeRuntimeHandler{{Name: "", Features: &corev1.NodeRuntimeHandlerFeatures{UserNamespaces: &userNamespaces}}}
	return n
}

func TestNodeFacts(t *testing.T) {
	c := fake.NewClientset(node("cp-1", "arm64", "6.12.0", true), node("w-1", "amd64", "6.12.0", true), node("w-2", "amd64", "6.12.0", true))
	archs, userNamespaces, err := nodeFacts(t.Context(), c)
	// The most common architecture comes first, as the one an image is read for
	if err != nil || !slices.Equal(archs, []string{"amd64", "arm64"}) || !userNamespaces {
		t.Errorf("got %v, %v, %v", archs, userNamespaces, err)
	}

	// One node too old for user namespaces is enough for none: a Pod may land on it
	c = fake.NewClientset(node("cp-1", "amd64", "6.12.0", true), node("w-1", "amd64", "5.15.0-91-generic", true))
	if _, userNamespaces, _ := nodeFacts(t.Context(), c); userNamespaces {
		t.Error("a 5.15 kernel ran user namespaces")
	}

	if _, _, err := nodeFacts(t.Context(), fake.NewClientset()); reasonOf(err) != "The cluster has no Nodes to run it on." {
		t.Errorf("no nodes: %v", err)
	}
}

func TestRunsOn(t *testing.T) {
	both := images.Image{Platforms: []string{"linux/amd64", "linux/arm64/v8"}}
	amd := images.Image{Platforms: []string{"linux/amd64"}}
	for _, c := range []struct {
		name  string
		img   images.Image
		archs []string
		want  []string
		fails bool
	}{
		{"built for every node", both, []string{"amd64", "arm64"}, nil, false},
		{"built for some", amd, []string{"amd64", "arm64"}, []string{"amd64"}, false},
		{"built for none", amd, []string{"arm64"}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := runsOn(c.img, c.archs)
			if !slices.Equal(got, c.want) || (err != nil) != c.fails {
				t.Errorf("got %v, %v", got, err)
			}
			if c.fails && !strings.Contains(reasonOf(err), "isn't built for arm64") {
				t.Errorf("reason %q", reasonOf(err))
			}
		})
	}
}

// discard is a log nobody reads.
func discard(runlog.Level, string, ...any) {}

func TestApplyAndPrune(t *testing.T) {
	tg := target{project: uuid.New(), environment: uuid.New(), service: uuid.New(), namespace: "shop", hostname: "api", userNamespaces: true}
	c := fake.NewClientset()
	// The fake API server picks no node ports, so this one does, as Kubernetes would
	c.PrependReactor("patch", "services", func(a k8stesting.Action) (bool, runtime.Object, error) {
		handled, obj, err := k8stesting.ObjectReaction(c.Tracker())(a)
		if svc, ok := obj.(*corev1.Service); ok && err == nil && svc.Spec.Type == corev1.ServiceTypeNodePort {
			for i := range svc.Spec.Ports {
				svc.Spec.Ports[i].NodePort = 31000 + svc.Spec.Ports[i].Port%1000
			}
			err = c.Tracker().Update(a.GetResource(), svc, svc.Namespace, metav1.UpdateOptions{FieldManager: "kube-apiserver"})
		}
		return handled, obj, err
	})
	first := render(tg, spec{number: 1, image: "nginx:1@sha256:" + strings.Repeat("a", 64), variables: map[string]string{"A": "1"},
		settings: Settings{Image: "nginx:1", Ports: []Port{{Number: 7777, OnNodes: true}}, CPU: 100, Memory: 64, Replicas: 2}})
	nodePorts, err := apply(t.Context(), c, first, discard)
	if err != nil {
		t.Fatal(err)
	}
	if nodePorts[7777] != 31777 {
		t.Errorf("node ports %v", nodePorts)
	}
	if err := prune(t.Context(), c, tg, first); err != nil {
		t.Fatal(err)
	}
	have := objectNames(t, c, tg.namespace)
	want := []string{"Deployment/api", "NetworkPolicy/api-nodes", "PodDisruptionBudget/api", "Secret/" + *first.secrets[0].Name, "Service/api", "Service/api-nodes"}
	if !slices.Equal(have, want) {
		t.Errorf("after the first release: %v, want %v", have, want)
	}

	// The next release closes the port on nodes, drops to one replica and changes a variable: what it no longer has goes
	next := render(tg, spec{number: 2, image: "nginx:1@sha256:" + strings.Repeat("a", 64), variables: map[string]string{"A": "2"},
		settings: Settings{Image: "nginx:1", Ports: []Port{{Number: 7777}}, CPU: 100, Memory: 64, Replicas: 1}})
	if _, err := apply(t.Context(), c, next, discard); err != nil {
		t.Fatal(err)
	}
	// Until it's live the old Secret stays, for replicas of the release before that still run
	if have := objectNames(t, c, tg.namespace); !slices.Contains(have, "Secret/"+*first.secrets[0].Name) {
		t.Errorf("the old Secret went before the rollout: %v", have)
	}
	if err := prune(t.Context(), c, tg, next); err != nil {
		t.Fatal(err)
	}
	want = []string{"Deployment/api", "Secret/" + *next.secrets[0].Name, "Service/api"}
	if have := objectNames(t, c, tg.namespace); !slices.Equal(have, want) {
		t.Errorf("after the next release: %v, want %v", have, want)
	}

	// Another service's objects are never touched
	other := target{service: uuid.New(), namespace: "shop", hostname: "web"}
	if _, err := apply(t.Context(), c, render(other, spec{number: 1, image: "nginx:1", settings: Settings{Ports: []Port{{Number: 80}}, Replicas: 1}}), discard); err != nil {
		t.Fatal(err)
	}
	if err := deleteObjects(t.Context(), c, tg.namespace, tg.service, func(string, string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	want = []string{"Deployment/api", "Deployment/web", "Service/web"}
	if have := objectNames(t, c, tg.namespace); !slices.Equal(have, want) {
		t.Errorf("after deleting one service's objects: %v, want %v", have, want)
	}
}

// objectNames lists the kinds of object Velrod makes in the namespace, as Kind/name, sorted.
func objectNames(t *testing.T, c *fake.Clientset, namespace string) []string {
	t.Helper()
	ctx, opts := t.Context(), metav1.ListOptions{}
	var names []string
	add := func(kind string, err error, items ...string) {
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range items {
			names = append(names, kind+"/"+n)
		}
	}
	secrets, err := c.CoreV1().Secrets(namespace).List(ctx, opts)
	add("Secret", err, namesOf(secrets.Items, func(s corev1.Secret) string { return s.Name })...)
	svcs, err := c.CoreV1().Services(namespace).List(ctx, opts)
	add("Service", err, namesOf(svcs.Items, func(s corev1.Service) string { return s.Name })...)
	policies, err := c.NetworkingV1().NetworkPolicies(namespace).List(ctx, opts)
	add("NetworkPolicy", err, namesOf(policies.Items, func(p networkingv1.NetworkPolicy) string { return p.Name })...)
	budgets, err := c.PolicyV1().PodDisruptionBudgets(namespace).List(ctx, opts)
	add("PodDisruptionBudget", err, namesOf(budgets.Items, func(b policyv1.PodDisruptionBudget) string { return b.Name })...)
	deps, err := c.AppsV1().Deployments(namespace).List(ctx, opts)
	add("Deployment", err, namesOf(deps.Items, func(d appsv1.Deployment) string { return d.Name })...)
	jobs, err := c.BatchV1().Jobs(namespace).List(ctx, opts)
	add("Job", err, namesOf(jobs.Items, func(j batchv1.Job) string { return j.Name })...)
	slices.Sort(names)
	return names
}

func namesOf[T any](items []T, name func(T) string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = name(it)
	}
	return out
}

func TestReasonOf(t *testing.T) {
	refused := k8serrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "api",
		errors.New("ValidatingAdmissionPolicy 'velrod-workloads' denied request: images must be pinned by digest"))
	for _, c := range []struct {
		err  error
		want string
	}{
		{&failure{"No node can take it."}, "No node can take it."},
		{&images.Error{Kind: images.NotFound, Reason: "No image nginx:9 exists."}, "No image nginx:9 exists."},
		{refused, "Kubernetes refused it: "},
		{errors.New("connection reset by peer"), "Velrod couldn't finish the deploy: "},
	} {
		if got := reasonOf(c.err); !strings.HasPrefix(got, c.want) {
			t.Errorf("reasonOf(%v) = %q, want it to start %q", c.err, got, c.want)
		}
	}
}
