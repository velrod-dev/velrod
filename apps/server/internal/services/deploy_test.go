package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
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

	if _, _, err := nodeFacts(t.Context(), fake.NewClientset()); reasonOf(err, deployFailed) != "The cluster has no Nodes to run it on." {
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
			if c.fails && !strings.Contains(reasonOf(err, deployFailed), "isn't built for arm64") {
				t.Errorf("reason %q", reasonOf(err, deployFailed))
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
	put := func(o objects) map[int]int {
		t.Helper()
		nodePorts, _, err := apply(t.Context(), c, tg, o, discard)
		if err != nil {
			t.Fatal(err)
		}
		return nodePorts
	}
	nodePorts := put(first)
	if nodePorts[7777] != 31777 {
		t.Errorf("node ports %v", nodePorts)
	}
	if err := prune(t.Context(), c, tg, first, true); err != nil {
		t.Fatal(err)
	}
	have := objectNames(t, c, tg.namespace)
	want := []string{"Deployment/api", "NetworkPolicy/api--nodes", "PodDisruptionBudget/api", "Secret/" + *first.secrets[0].Name, "Service/api", "Service/api--nodes"}
	if !slices.Equal(have, want) {
		t.Errorf("after the first release: %v, want %v", have, want)
	}

	// The next release closes the port on nodes, drops to one replica and changes a variable: what it no longer has goes
	next := render(tg, spec{number: 2, image: "nginx:1@sha256:" + strings.Repeat("a", 64), variables: map[string]string{"A": "2"},
		settings: Settings{Image: "nginx:1", Ports: []Port{{Number: 7777}}, CPU: 100, Memory: 64, Replicas: 1}})
	put(next)
	// Until it's live the old Secret stays, for replicas of the release before that still run
	if have := objectNames(t, c, tg.namespace); !slices.Contains(have, "Secret/"+*first.secrets[0].Name) {
		t.Errorf("the old Secret went before the rollout: %v", have)
	}
	if err := prune(t.Context(), c, tg, next, true); err != nil {
		t.Fatal(err)
	}
	want = []string{"Deployment/api", "Secret/" + *next.secrets[0].Name, "Service/api"}
	if have := objectNames(t, c, tg.namespace); !slices.Equal(have, want) {
		t.Errorf("after the next release: %v, want %v", have, want)
	}

	// Another service's objects are never touched
	other := target{service: uuid.New(), namespace: "shop", hostname: "web"}
	put(render(other, spec{number: 1, image: "nginx:1", settings: Settings{Ports: []Port{{Number: 80}}, Replicas: 1}}))
	if err := deleteAll(t.Context(), c, tg); err != nil {
		t.Fatal(err)
	}
	want = []string{"Deployment/web", "Service/web"}
	if have := objectNames(t, c, tg.namespace); !slices.Equal(have, want) {
		t.Errorf("after deleting one service's objects: %v, want %v", have, want)
	}
}

// A release is live only once the ports it doesn't have are closed: a moment's failure to is tried again, and a lasting
// one fails the deploy
func TestPutCloses(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	was := []Port{{Number: 80, OnNodes: true}, {Number: 81, OnNodes: true}, {Number: 82}}
	release := func(number int, ports []Port) spec {
		return spec{number: number, image: "nginx:1@sha256:" + strings.Repeat("a", 64), settings: Settings{Image: "nginx:1", Ports: ports, CPU: 100, Memory: 64, Replicas: 1}}
	}
	for _, tc := range []struct {
		name  string
		ports []Port
		// what fails once v2's rollout is done, how many times
		verb, resource string
		fails          int
		live           bool
		// open is what's open on nodes after
		open []int32
	}{
		{"one port's closed", []Port{{Number: 80, OnNodes: true}, {Number: 81}}, "patch", "services", 2, true, []int32{80}},
		{"its policy", []Port{{Number: 80, OnNodes: true}, {Number: 81}}, "patch", "networkpolicies", 2, true, []int32{80}},
		{"none's left open", []Port{{Number: 80}}, "delete", "services", 2, true, nil},
		{"can't close", []Port{{Number: 80, OnNodes: true}, {Number: 81}}, "patch", "services", 1000, false, []int32{80, 81}},
		{"can't delete", []Port{{Number: 80}}, "delete", "networkpolicies", 1000, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fake.NewClientset()
			rolled := false
			c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
				obj, err := c.Tracker().Get(a.GetResource(), a.GetNamespace(), "api")
				if err != nil {
					return true, nil, err
				}
				d := obj.(*appsv1.Deployment).DeepCopy()
				d.Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
				rolled = d.Annotations[releaseAnnotation] == "2"
				return true, d, nil
			})
			failed := 0
			c.PrependReactor(tc.verb, tc.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				if !rolled || failed == tc.fails {
					return false, nil, nil
				}
				failed++
				return true, nil, errors.New("connection reset by peer")
			})
			d := &Deployer{domains: &leads{}, poll: time.Millisecond, now: time.Now}
			going := func() error { return nil }
			within := 5 * time.Second
			if !tc.live {
				within = 200 * time.Millisecond
			}
			if _, err := d.put(t.Context(), &kube.Conn{Clients: c}, tg, release(1, was), nil, discard, going); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), within)
			defer cancel()
			nodePorts, err := d.put(ctx, &kube.Conn{Clients: c}, tg, release(2, tc.ports), was, discard, going)
			if (err == nil) != tc.live || failed == 0 || !tc.live && !strings.Contains(err.Error(), "connection reset") {
				t.Errorf("put = %v, %v, after %d failures", nodePorts, err, failed)
			}
			var open []int32
			if svc, err := c.CoreV1().Services("shop").Get(t.Context(), "api--nodes", metav1.GetOptions{}); err == nil {
				for _, p := range svc.Spec.Ports {
					open = append(open, p.Port)
				}
			}
			if slices.Sort(open); !slices.Equal(open, tc.open) {
				t.Errorf("open on nodes: %v, want %v", open, tc.open)
			}
			if policy, err := c.NetworkingV1().NetworkPolicies("shop").Get(t.Context(), "api--nodes", metav1.GetOptions{}); tc.live && (err == nil) != (tc.open != nil) {
				t.Errorf("the policy that lets anyone in: %v", err)
			} else if tc.live && err == nil && len(policy.Spec.Ingress) != len(tc.open) {
				t.Errorf("anyone's let in to %d ports, want %d", len(policy.Spec.Ingress), len(tc.open))
			}
		})
	}
}

// Going back goes on until the cluster takes the live release again. When it never does, the one that failed still runs,
// so it keeps its Secrets, but not the ports it opened
func TestPutBackGoesOn(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	release := func(number int, back bool, ports ...Port) spec {
		return spec{number: number, back: back, image: "nginx:1@sha256:" + strings.Repeat("a", 64), variables: map[string]string{"V": fmt.Sprint(number)},
			settings: Settings{Image: "nginx:1", Ports: ports, CPU: 100, Memory: 64, Replicas: 1}}
	}
	for _, tc := range []struct {
		name  string
		fails int
		back  bool
	}{{"away for a while", 20, true}, {"away for good", 1 << 30, false}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := fake.NewClientset()
				c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
					obj, err := c.Tracker().Get(a.GetResource(), "shop", "api")
					if err != nil {
						return true, nil, err
					}
					d := obj.(*appsv1.Deployment).DeepCopy()
					d.Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
					return true, d, nil
				})
				d := &Deployer{domains: &leads{}, poll: 2 * time.Second, backFor: backTimeout, now: time.Now}
				going := func() error { return nil }
				var lines []string
				log := func(_ runlog.Level, format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
				failed := release(2, false, Port{Number: 80}, Port{Number: 8080, OnNodes: true})
				if _, err := d.put(t.Context(), &kube.Conn{Clients: c}, tg, failed, nil, discard, going); err != nil {
					t.Fatal(err)
				}
				tries := 0
				c.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
					tries++
					return tries <= tc.fails, nil, fmt.Errorf("patch https://cluster: %w", &kube.LoginError{Reason: "Velrod couldn't log in to cp-1."})
				})
				_, err := d.put(t.Context(), &kube.Conn{Clients: c}, tg, release(1, true, Port{Number: 80}), nil, log, going)
				if _, stuck := errors.AsType[unapplied](err); stuck == tc.back || (err == nil) != tc.back {
					t.Errorf("after %d tries: %v", tries, err)
				}
				if count(lines, "couldn't put v1 back, so it tries again: Velrod couldn't log in to cp-1.") != 1 {
					t.Errorf("log %q", lines)
				}
				have := objectNames(t, c, "shop")
				if slices.Contains(have, "Service/api--nodes") || slices.Contains(have, "NetworkPolicy/api--nodes") {
					t.Errorf("still open on nodes: %v", have)
				}
				reads := "Secret/" + *render(tg, failed).secrets[0].Name
				if slices.Contains(have, reads) == tc.back {
					t.Errorf("v2's Secret among %v", have)
				}
			})
		})
	}
}

// A Deployment that ran out of time as another release rolled out still says so as the one put back is applied, which
// isn't of it. Running out of time anew is
func TestPutBackAfterTimeout(t *testing.T) {
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	s := spec{number: 1, back: true, image: "nginx:1@sha256:" + strings.Repeat("a", 64), settings: Settings{Image: "nginx:1", CPU: 100, Memory: 64, Replicas: 1}}
	timed := func(at time.Time) appsv1.DeploymentStatus {
		return appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing,
			Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded", Message: "timed out", LastUpdateTime: metav1.NewTime(at)}}}
	}
	before := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		then appsv1.DeploymentStatus
		ok   bool
	}{
		{"it comes back", appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}, true},
		{"it runs out of time too", timed(before.Add(10 * time.Minute)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fake.NewClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop"}, Status: timed(before)})
			reads := 0
			c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
				obj, err := c.Tracker().Get(a.GetResource(), "shop", "api")
				if err != nil {
					return true, nil, err
				}
				d := obj.(*appsv1.Deployment).DeepCopy()
				if reads++; reads > 3 {
					d.Status = tc.then
				}
				return true, d, nil
			})
			d := &Deployer{domains: &leads{}, poll: time.Millisecond, backFor: time.Second, now: time.Now}
			if _, err := d.put(t.Context(), &kube.Conn{Clients: c}, tg, s, nil, discard, func() error { return nil }); (err == nil) != tc.ok || reads != 4 {
				t.Errorf("after %d reads: %v", reads, err)
			}
		})
	}
}

// unanswering is a cluster that takes requests and never answers them, keeping those no deadline ends
type unanswering struct{ endless []string }

func (u *unanswering) RoundTrip(r *http.Request) (*http.Response, error) {
	if _, ok := r.Context().Deadline(); !ok {
		u.endless = append(u.endless, r.Method+" "+r.URL.Path)
		return nil, errors.New("no deadline")
	}
	return nil, context.DeadlineExceeded
}

// Going back, applying and closing end though the cluster never answers, whatever the worker's own context
func TestRequestsEnd(t *testing.T) {
	store, _, ctx := newStore(t)
	u := &unanswering{}
	c, err := kubernetes.NewForConfig(&rest.Config{Host: "http://cluster", Transport: u})
	if err != nil {
		t.Fatal(err)
	}
	tg := target{service: uuid.New(), namespace: "shop", hostname: "api"}
	d := &Deployer{store: store, domains: &leads{}, poll: time.Millisecond, backFor: backTimeout, now: time.Now}
	live := deployed{release: Release{Number: 1, Image: "nginx:1", Settings: Settings{Image: "nginx:1", CPU: 100, Memory: 64, Replicas: 1}}, variables: map[string]string{"A": "1"}}
	// It would go on for minutes, so the worker stops a moment in, which is no deadline
	stopped, stop := context.WithCancel(ctx)
	time.AfterFunc(50*time.Millisecond, stop)
	d.goBack(stopped, &kube.Conn{Clients: c}, clusters.Cluster{}, tg, nil, &run{previous: &live}, errors.New("no answer"), discard)
	d.goBack(ctx, &kube.Conn{Clients: c}, clusters.Cluster{}, tg, nil, &run{}, &cancelled{}, discard)
	if _, err := d.put(ctx, &kube.Conn{Clients: c}, tg, spec{number: 1, image: "nginx:1", settings: live.release.Settings}, nil, discard, func() error { return nil }); err == nil {
		t.Error("applied to a cluster that never answers")
	}
	ending, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := d.stopCommands(ending, c, tg, "", time.Minute, discard); err == nil {
		t.Error("stopped commands on a cluster that never answers")
	}
	if len(u.endless) > 0 {
		t.Errorf("nothing ends %v", u.endless)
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
	sets, err := c.AppsV1().StatefulSets(namespace).List(ctx, opts)
	add("StatefulSet", err, namesOf(sets.Items, func(s appsv1.StatefulSet) string { return s.Name })...)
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
		if got := reasonOf(c.err, deployFailed); !strings.HasPrefix(got, c.want) {
			t.Errorf("reasonOf(%v) = %q, want it to start %q", c.err, got, c.want)
		}
	}
}

// prepared is a Preparer whose namespaces are always ready.
type prepared struct{}

func (prepared) Prepare(context.Context, clusters.Cluster, projects.Project, projects.Environment) error {
	return nil
}

func (prepared) Admit(context.Context, clusters.Cluster, projects.Project, projects.Environment) (bool, error) {
	return true, nil
}

func (prepared) Delete(context.Context, clusters.Cluster, projects.Environment) error  { return nil }
func (prepared) Discard(context.Context, clusters.Cluster, projects.Environment) error { return nil }

// kept is Volumes that are all on w-1, or fail with err, which remembers what it was asked to make.
type kept struct {
	err    error
	made   []uuid.UUID
	need   volumes.Need
	looked int
	// unkept is whether its disks aren't there to keep yet
	unkept bool
	// stays is why they can't move, and moves what moving them does, nil for nothing
	stays error
	moves func(context.Context, volumes.Move) error
	swept int
}

func (k *kept) Unfit(context.Context, kubernetes.Interface, clusters.Cluster, volumes.Need) ([]string, error) {
	return nil, nil
}

func (k *kept) CanMove(context.Context, kubernetes.Interface, clusters.Cluster, volumes.Move, volumes.Need) error {
	return k.stays
}

func (k *kept) Move(ctx context.Context, _ clusters.Cluster, m volumes.Move, _ func(string)) error {
	if k.moves == nil {
		return nil
	}
	return k.moves(ctx, m)
}

func (k *kept) Sweep(context.Context, clusters.Cluster) error {
	k.swept++
	return nil
}

func (k *kept) Ensure(_ context.Context, _ kubernetes.Interface, _ volumes.Root, _ clusters.Cluster, ids []uuid.UUID, need volumes.Need, _ func(string)) ([]volumes.Volume, error) {
	k.made, k.need = append(k.made, ids...), need
	list := make([]volumes.Volume, len(ids))
	for i, id := range ids {
		list[i] = volumes.Volume{ID: id, Claim: "files-" + id.String()[28:], NodeName: "w-1"}
	}
	return list, k.err
}

func (k *kept) Keep(context.Context, volumes.Root, []uuid.UUID) (bool, error) { return !k.unkept, nil }

func (k *kept) LookAt(context.Context, clusters.Cluster, []uuid.UUID) error {
	k.looked++
	return nil
}

func (*kept) Undone(context.Context, clusters.Cluster, time.Time) error { return nil }

// readable is an ImageReader that reads every image as one built for amd64, or fails with err, after meanwhile, if set.
type readable struct {
	err       error
	meanwhile func()
}

func (r *readable) Read(_ context.Context, ref string, _ *images.Login, _ string) (images.Image, error) {
	if r.meanwhile != nil {
		r.meanwhile()
	}
	return images.Image{Repository: "docker.io/library/nginx", Tag: "1.29", Digest: "sha256:aaa", Platforms: []string{"linux/amd64"}}, r.err
}

// TestDeploy deploys through every step, from the queued release to its end, on a fake cluster whose rollouts and Jobs
// finish at once.
func TestDeploy(t *testing.T) {
	store, pool, ctx := newStore(t)
	c := fake.NewClientset(node("w-1", "amd64", "6.12.0", true))
	deployments := appsv1.SchemeGroupVersion.WithResource("deployments")
	stuck := false
	c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		obj, err := c.Tracker().Get(deployments, a.GetNamespace(), a.(k8stesting.GetAction).GetName())
		if err != nil {
			return true, nil, err
		}
		d := obj.(*appsv1.Deployment).DeepCopy()
		n := *d.Spec.Replicas
		d.Status = appsv1.DeploymentStatus{Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n}
		if stuck && d.Annotations[releaseAnnotation] != "3" {
			d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Reason: "ProgressDeadlineExceeded", Message: "timed out"}}
		}
		return true, d, nil
	})
	finished := batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}
	c.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &batchv1.Job{Status: finished}, nil
	})
	c.PrependReactor("list", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		handled, obj, err := k8stesting.ObjectReaction(c.Tracker())(a)
		if jobs, ok := obj.(*batchv1.JobList); ok {
			for i := range jobs.Items {
				if jobs.Items[i].Name != "api-v0-pre-deploy" {
					jobs.Items[i].Status = finished
				}
			}
		}
		return handled, obj, err
	})
	reader := &readable{}
	d := NewDeployer(store, setUp{}, prepared{}, connected{c}, reader, &leads{}, &kept{})
	d.poll = time.Millisecond

	settings := web("nginx:1.29")
	settings.Replicas, settings.PreDeploy = 2, "./migrate up"
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: settings, Variables: map[string]string{"A": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	// deploy makes a release, runs it, and checks how it ended, and the service with it
	deploy := func(want ReleaseStatus, stopped bool, replicas int32) {
		t.Helper()
		queued, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.deploy(ctx, queued[0].ID); err != nil {
			t.Fatal(err)
		}
		r, _ := store.Release(ctx, queued[0].ID)
		got, _ := store.Get(ctx, svc.ID)
		if r.Status != want || got.Stopped != stopped {
			lines, _ := store.Logs(ctx, r.ID, 0, 100)
			t.Fatalf("v%d %s (%s), stopped %v; want %s, %v\n%+v", r.Number, r.Status, r.Reason, got.Stopped, want, stopped, lines)
		}
		obj, err := c.Tracker().Get(deployments, "shop-production", "api")
		if replicas < 0 {
			if err == nil {
				t.Error("there's a Deployment")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if n := *obj.(*appsv1.Deployment).Spec.Replicas; n != replicas {
			t.Errorf("v%d left %d replicas, want %d", r.Number, n, replicas)
		}
	}

	// v1's image can't be read, so nothing's applied; v2 goes live, its pre-deploy command first
	reader.err = &images.Error{Kind: images.NotFound, Reason: "No such image."}
	deploy(ReleaseFailed, false, -1)
	reader.err = nil
	deploy(ReleaseLive, false, 2)
	if have := objectNames(t, c, "shop-production"); !slices.Contains(have, "Job/api-v2-pre-deploy") {
		t.Errorf("the pre-deploy command didn't run: %v", have)
	}

	// One a crashed worker left running is stopped before anything of the next release
	jobs := batchv1.SchemeGroupVersion.WithResource("jobs")
	left := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "api-v0-pre-deploy", Namespace: "shop-production", Labels: map[string]string{serviceLabel: svc.ID.String()}}}
	if err := c.Tracker().Create(jobs, left, "shop-production"); err != nil {
		t.Fatal(err)
	}
	c.ClearActions()
	deploy(ReleaseLive, false, 2)
	stopped := slices.IndexFunc(c.Actions(), func(a k8stesting.Action) bool {
		d, ok := a.(k8stesting.DeleteAction)
		return ok && d.GetName() == "api-v0-pre-deploy"
	})
	if applied := slices.IndexFunc(c.Actions(), func(a k8stesting.Action) bool { return a.GetVerb() == "patch" }); stopped < 0 || applied < stopped {
		t.Errorf("stopped the command left running at %d, and applied the release at %d", stopped, applied)
	}

	// Stopped, it stays so through deploys that fail, before anything's applied and after, until one goes live
	if _, err := pool.Exec(ctx, `UPDATE service_settings SET stopped = true WHERE service_id = $1`, svc.ID); err != nil {
		t.Fatal(err)
	}
	reader.err = &images.Error{Kind: images.NotFound, Reason: "No such image."}
	deploy(ReleaseFailed, true, 2) // As the fake cluster has it: nothing touched it
	reader.err, stuck = nil, true
	deploy(ReleaseFailed, true, 0)
	stuck = false
	deploy(ReleaseLive, false, 2)

	// A deploy that moves its port keeps the old one open until its replicas are the only ones, each to its own
	// replicas by name, and going back never closes it
	settings.Ports = []Port{{Number: 8080}}
	if _, err := store.Update(ctx, svc.ID, Change{Settings: &settings}); err != nil {
		t.Fatal(err)
	}
	ports := func() (open []string) {
		obj, err := c.Tracker().Get(corev1.SchemeGroupVersion.WithResource("services"), "shop-production", "api")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range obj.(*corev1.Service).Spec.Ports {
			open = append(open, fmt.Sprintf("%d to %s", p.Port, p.TargetPort.String()))
		}
		slices.Sort(open)
		return open
	}
	var during []string
	c.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if during == nil {
			during = ports()
		}
		return false, nil, nil
	})
	both := []string{"80 to port-80", "8080 to port-8080"}
	stuck = true
	deploy(ReleaseFailed, false, 2)
	if after := ports(); !slices.Equal(during, both) || !slices.Equal(after, both[:1]) {
		t.Errorf("a failed move of the port had %v open, then %v", during, after)
	}
	during, stuck = nil, false
	deploy(ReleaseLive, false, 2)
	if after := ports(); !slices.Equal(during, both) || !slices.Equal(after, both[1:]) {
		t.Errorf("a move of the port had %v open, then %v", during, after)
	}

	// Deleted while it deploys, it stops with nothing applied or put back, and its objects go only after it has
	remove := NewDeleteWorker(d)
	work := func() error {
		return remove.Work(ctx, &river.Job[DeleteArgs]{Args: DeleteArgs{ServiceID: svc.ID}})
	}
	queue := func() uuid.UUID {
		t.Helper()
		queued, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
		if err != nil {
			t.Fatal(err)
		}
		return queued[0].ID
	}
	var next uuid.UUID
	var waiting error
	reader.meanwhile = func() {
		next = queue()
		if _, err := store.Delete(ctx, svc.ID, false); err != nil {
			t.Fatal(err)
		}
		waiting = work()
	}
	c.ClearActions()
	ended := func(id uuid.UUID) {
		t.Helper()
		if err := d.deploy(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got, _ := store.Release(ctx, id); got.Status != ReleaseCancelled {
			t.Errorf("v%d is %s", got.Number, got.Status)
		}
	}
	ended(queue())
	ended(next)
	if _, ok := errors.AsType[*river.JobSnoozeError](waiting); !ok {
		t.Errorf("deleting beside a deploy: %v", waiting)
	}
	for _, a := range c.Actions() {
		if a.GetVerb() == "patch" || a.GetVerb() == "delete" {
			t.Errorf("%s of %s while the service was being deleted", a.GetVerb(), a.GetResource().Resource)
		}
	}
	if err := work(); err != nil {
		t.Fatal(err)
	}
	if have := objectNames(t, c, "shop-production"); len(have) != 0 {
		t.Errorf("left behind: %v", have)
	}
	if _, err := store.Get(ctx, svc.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the service: %v", err)
	}
}
