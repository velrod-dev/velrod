package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
)

// lab is a store with a deployer on a fake cluster, whose rollouts finish at once but for the releases in stuck, and
// whose Jobs do unless running.
type lab struct {
	store   *Store
	pool    *pgxpool.Pool
	ctx     context.Context
	c       *fake.Clientset
	d       *Deployer
	svc     Service
	stuck   []string
	running bool
	reads   int
	// leads is where its domains were led
	leads leads
}

func newLab(t *testing.T, settings Settings) *lab {
	t.Helper()
	l := &lab{c: fake.NewClientset(node("w-1", "amd64", "6.12.0", true))}
	l.store, l.pool, l.ctx = newStore(t)
	l.c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		obj, err := l.c.Tracker().Get(a.GetResource(), a.GetNamespace(), a.(k8stesting.GetAction).GetName())
		if err != nil {
			return true, nil, err
		}
		d := obj.(*appsv1.Deployment).DeepCopy()
		n := *d.Spec.Replicas
		d.Status = appsv1.DeploymentStatus{Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n}
		if slices.Contains(l.stuck, d.Annotations[releaseAnnotation]) {
			d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Reason: "ProgressDeadlineExceeded", Message: "timed out"}}
		}
		return true, d, nil
	})
	status := func() (s batchv1.JobStatus) {
		if !l.running {
			s.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
		}
		return s
	}
	l.c.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &batchv1.Job{Status: status()}, nil
	})
	l.c.PrependReactor("list", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		handled, obj, err := k8stesting.ObjectReaction(l.c.Tracker())(a)
		if list, ok := obj.(*batchv1.JobList); ok {
			for i := range list.Items {
				list.Items[i].Status = status()
			}
		}
		return handled, obj, err
	})
	l.d = NewDeployer(l.store, setUp{}, prepared{}, connected{l.c}, &readable{meanwhile: func() { l.reads++ }}, &l.leads)
	l.d.poll = time.Millisecond
	var err error
	if l.svc, err = l.store.Create(l.ctx, project(t, l.pool, "shop"), New{Name: "API", Settings: settings}); err != nil {
		t.Fatal(err)
	}
	return l
}

// change saves the service's settings, and queues a release of them.
func (l *lab) change(t *testing.T, settings Settings) uuid.UUID {
	t.Helper()
	if _, err := l.store.Update(l.ctx, l.svc.ID, Change{Settings: &settings}); err != nil {
		t.Fatal(err)
	}
	queued, err := l.store.Deploy(l.ctx, []uuid.UUID{l.svc.ID})
	if err != nil {
		t.Fatal(err)
	}
	return queued[0].ID
}

func (l *lab) release(t *testing.T, id uuid.UUID, want ReleaseStatus) Release {
	t.Helper()
	r, err := l.store.Release(l.ctx, id)
	if err != nil || r.Status != want {
		lines, _ := l.store.Logs(l.ctx, id, 0, 100)
		t.Fatalf("v%d is %s (%s), %v; want %s\n%+v", r.Number, r.Status, r.Reason, err, want, lines)
	}
	return r
}

// cutOff is the context of a worker that stops once it has applied a Deployment.
func (l *lab) cutOff() context.Context {
	ctx, stop := context.WithCancel(l.ctx)
	l.c.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if ctx.Err() == nil {
			stop()
			return true, nil, context.Canceled
		}
		return false, nil, nil
	})
	return ctx
}

func (l *lab) said(id uuid.UUID) (out []string) {
	lines, _ := l.store.Logs(l.ctx, id, 0, 100)
	for _, line := range lines {
		out = append(out, line.Message)
	}
	return out
}

func (l *lab) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := l.pool.Exec(l.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func count(list []string, part string) (n int) {
	for _, s := range list {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

// unreached is a Connector to a cluster that's out of reach
type unreached struct{}

func (unreached) Connect(context.Context, clusters.Cluster, kube.Account) (*kube.Conn, error) {
	return nil, &kube.LoginError{Reason: "Velrod couldn't log in to cp-1."}
}

// A worker that stops part way through a deploy leaves it for the next, which goes on with the same image and the same
// pre-deploy command, and one that stops while going back only goes back
func TestDeployCarriesOn(t *testing.T) {
	settings := web("nginx:1.29")
	settings.PreDeploy = "./migrate up"
	l := newLab(t, settings)
	first := l.change(t, settings)
	job := batchv1.SchemeGroupVersion.WithResource("jobs")

	ctx, stop := context.WithCancel(l.ctx)
	l.running = true
	looks := 0
	l.c.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		if looks++; looks == 3 {
			stop()
		}
		return false, nil, nil
	})
	if err := l.d.deploy(ctx, first); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: %v, want the cancellation, for River to put the job back", err)
	}
	l.release(t, first, ReleaseDeploying)
	if _, err := l.c.Tracker().Get(job, "shop-production", "api-v1-pre-deploy"); err != nil {
		t.Errorf("the command didn't go on: %v", err)
	}
	l.running = false
	// Its cluster out of reach as the next begins, it waits for it, saying so once, and holds up nothing meanwhile
	l.d.connect = unreached{}
	for range 5 {
		if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, first)); !ok {
			t.Error("it didn't wait for its cluster")
		}
		l.release(t, first, ReleaseQueued)
	}
	l.d.connect = connected{l.c}
	l.c.ClearActions()
	if err := l.d.deploy(l.ctx, first); err != nil {
		t.Fatal(err)
	}
	if r := l.release(t, first, ReleaseLive); l.reads != 1 || !strings.HasSuffix(r.Image, "@sha256:aaa") {
		t.Errorf("read the image %d times, to run %s", l.reads, r.Image)
	}
	for _, a := range l.c.Actions() {
		if a.GetVerb() == "delete" && a.GetResource().Resource == "jobs" {
			t.Error("the next try stopped the command")
		}
	}
	if said := l.said(first); count(said, "Carrying on with v1 of API") != 1 || count(said, "It carries on with v1 once it's started again") != 1 ||
		count(said, "Waiting for the cluster to take it. Velrod couldn't log in to cp-1.") != 1 {
		t.Errorf("log %q", said)
	}

	// v2 fails, and the worker stops as it goes back
	settings.PreDeploy = ""
	l.stuck = []string{"2"}
	second := l.change(t, settings)
	ctx, stop = context.WithCancel(l.ctx)
	l.c.PrependReactor("patch", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), `"`+releaseAnnotation+`":"1"`) {
			stop()
		}
		return false, nil, nil
	})
	if err := l.d.deploy(ctx, second); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped while going back: %v", err)
	}
	l.release(t, second, ReleaseDeploying)
	l.stuck = nil
	l.c.ClearActions()
	if err := l.d.deploy(l.ctx, second); err != nil {
		t.Fatal(err)
	}
	if r := l.release(t, second, ReleaseFailed); !strings.Contains(r.Reason, "timed out") {
		t.Errorf("reason %q", r.Reason)
	}
	for _, a := range l.c.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok && strings.Contains(string(p.GetPatch()), `"`+releaseAnnotation+`":"2"`) {
			t.Error("the next try deployed what failed again")
		}
	}

	// One cancelled while its worker was away stops its command, and goes back
	settings.PreDeploy = "./migrate up"
	third := l.change(t, settings)
	ctx, stop = context.WithCancel(l.ctx)
	defer stop()
	l.running, looks = true, 0
	if err := l.d.deploy(ctx, third); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: %v", err)
	}
	if _, err := l.store.Cancel(l.ctx, third); err != nil {
		t.Fatal(err)
	}
	if err := l.d.deploy(l.ctx, third); err != nil {
		t.Fatal(err)
	}
	l.release(t, third, ReleaseCancelled)
	if _, err := l.c.Tracker().Get(job, "shop-production", "api-v3-pre-deploy"); err == nil {
		t.Error("the cancelled release's command still runs")
	}
}

// A worker that stops while it waits for a pre-deploy command to end leaves that to the next, which never runs the
// command again, whether the deploy was cancelled or failed
func TestStoppingACommandCarriesOn(t *testing.T) {
	settings := web("nginx:1.29")
	settings.PreDeploy = "./migrate up"
	for _, tc := range []struct {
		name   string
		cancel bool
		want   ReleaseStatus
	}{{"cancelled", true, ReleaseCancelled}, {"failed", false, ReleaseFailed}} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t, settings)
			id := l.change(t, settings)
			ctx, stop := context.WithCancel(l.ctx)
			defer stop()
			// The command's node is down, so its Pod never says it ended
			l.running = true
			started := metav1.Now()
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-v1-pre-deploy-x", Namespace: "shop-production", CreationTimestamp: started,
				Labels: map[string]string{preDeployLabel: l.svc.ID.String(), batchv1.JobNameLabel: "api-v1-pre-deploy"}},
				Status: corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &started}}
			if err := l.c.Tracker().Add(pod); err != nil {
				t.Fatal(err)
			}
			looks := 0
			l.c.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				if looks++; looks == 3 && tc.cancel {
					if _, err := l.store.Cancel(l.ctx, id); err != nil {
						t.Error(err)
					}
				}
				if !tc.cancel {
					pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "pre-deploy", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "no"}}}}
					_ = l.c.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), pod, "shop-production")
				}
				return false, nil, nil
			})
			waits := 0
			l.c.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				time.AfterFunc(20*time.Millisecond, stop)
				waits++
				return false, nil, nil
			})
			ended := make(chan error, 1)
			go func() { ended <- l.d.deploy(ctx, id) }()
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) || waits != 1 {
					t.Fatalf("stopped: %v, after stopping the command %d times", err, waits)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the worker's stop didn't end the wait")
			}
			l.release(t, id, ReleaseDeploying)
			if said := l.said(id); count(said, "couldn't stop the pre-deploy command") != 0 {
				t.Errorf("log %q", said)
			}

			if err := l.c.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop-production", pod.Name); err != nil {
				t.Fatal(err)
			}
			l.c.ClearActions()
			if err := l.d.deploy(l.ctx, id); err != nil {
				t.Fatal(err)
			}
			l.release(t, id, tc.want)
			for _, a := range l.c.Actions() {
				if a.GetVerb() == "patch" && a.GetResource().Resource == "jobs" {
					t.Error("the command ran again")
				}
			}
		})
	}
}

// A pre-deploy command never runs twice for one release: not once it finished, and not when nobody knows how it ended
func TestPreDeployRunsOnce(t *testing.T) {
	settings := web("nginx:1.29")
	settings.PreDeploy = "./migrate up"
	for _, tc := range []struct {
		name, state string
		want        ReleaseStatus
	}{{"finished", "finished", ReleaseLive}, {"its Job gone", "started", ReleaseFailed}} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t, settings)
			id := l.change(t, settings)
			// The worker stops as the rollout follows the command, over by then
			ctx := l.cutOff()
			if err := l.d.deploy(ctx, id); !errors.Is(err, context.Canceled) {
				t.Fatalf("stopped: %v", err)
			}
			var state string
			if err := l.pool.QueryRow(l.ctx, `SELECT pre_deploy FROM releases WHERE id = $1`, id).Scan(&state); err != nil || state != "finished" {
				t.Errorf("recorded %q, %v", state, err)
			}
			l.exec(t, `UPDATE releases SET pre_deploy = $2 WHERE id = $1`, id, tc.state)
			// Over an hour later, Kubernetes has deleted its Job
			l.c.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, k8serrors.NewNotFound(batchv1.Resource("jobs"), "api-v1-pre-deploy")
			})
			l.c.ClearActions()
			if err := l.d.deploy(l.ctx, id); err != nil {
				t.Fatal(err)
			}
			if r := l.release(t, id, tc.want); tc.want == ReleaseFailed && !strings.Contains(r.Reason, "won't run it twice") {
				t.Errorf("reason %q", r.Reason)
			}
			for _, a := range l.c.Actions() {
				if a.GetVerb() == "patch" && a.GetResource().Resource == "jobs" {
					t.Error("the command ran again")
				}
			}
		})
	}
}

// Whatever leaves the cluster without what's live, a release that puts it back follows, which waits for the cluster for
// as long as it takes
func TestSettles(t *testing.T) {
	settings := web("nginx:1.29")
	l := newLab(t, settings)
	snoozed := func(id uuid.UUID) {
		t.Helper()
		if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, id)); !ok {
			t.Error("it didn't wait")
		}
	}
	deploy := func(id uuid.UUID, want ReleaseStatus) {
		t.Helper()
		if err := l.d.deploy(l.ctx, id); err != nil {
			t.Fatal(err)
		}
		l.release(t, id, want)
	}
	latest := func(number, of int) Release {
		t.Helper()
		got, err := l.store.Get(l.ctx, l.svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r := *got.Latest; r.Number != number || r.PutsBack != (of > 0) || of > 0 && (r.RedeployOfNumber != of || r.RequestedBy.Name != "") {
			t.Fatalf("latest is v%d (%s), of v%d, by %q; want v%d of v%d", r.Number, r.Status, r.RedeployOfNumber, r.RequestedBy.Name, number, of)
		}
		return *got.Latest
	}
	running := func(want int) {
		t.Helper()
		obj, err := l.c.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("deployments"), "shop-production", "api")
		if err != nil {
			t.Fatal(err)
		}
		if got := obj.(*appsv1.Deployment).Annotations[releaseAnnotation]; got != fmt.Sprint(want) {
			t.Errorf("the cluster has v%s, want v%d", got, want)
		}
	}
	deploy(l.change(t, settings), ReleaseLive)

	// v2 is cut off part way, and its next try can't reach the cluster; v3 takes its place, and can't either
	settings.Memory = 128
	v2, ctx := l.change(t, settings), l.cutOff()
	if err := l.d.deploy(ctx, v2); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: %v", err)
	}
	l.d.connect = unreached{}
	snoozed(v2)
	v3 := l.change(t, settings)
	if err := l.d.deploy(l.ctx, v2); err != nil {
		t.Fatal(err)
	}
	l.release(t, v2, ReleaseSuperseded)
	deploy(v3, ReleaseFailed)
	running(2)
	// So v1 goes back on, once it can
	v4 := latest(4, 1)
	for range 3 {
		snoozed(v4.ID)
	}
	if said := l.said(v4.ID); count(said, "Waiting for the cluster to take it.") != 1 || len(said) != 1 {
		t.Errorf("log %q", said)
	}
	l.d.connect = connected{l.c}
	deploy(v4.ID, ReleaseLive)
	if said := l.said(v4.ID); count(said, "Putting v1 of API back, as v4") != 1 {
		t.Errorf("log %q", said)
	}
	running(4)
	latest(4, 1)

	// A release that never touches the cluster has nothing to put back, unless it was left so before: v6 was on its way as
	// rolling the cluster back undid v4
	reader := l.d.images.(*readable)
	reader.err = errors.New("no such image")
	settings.Image = "nginx:typo"
	deploy(l.change(t, settings), ReleaseFailed)
	latest(5, 0)
	v6 := l.change(t, settings)
	cluster := l.svc.Environment.ClusterID
	undo := func() {
		t.Helper()
		if err := l.d.putBack(l.ctx, cluster, time.Now().Add(-time.Hour), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	undo()
	latest(6, 0)
	deploy(v6, ReleaseFailed)
	deploy(latest(7, 4).ID, ReleaseLive)

	// The same when it's cancelled before it ran, or takes the place of the one that puts it back
	v8 := l.change(t, settings)
	undo()
	if _, err := l.store.Cancel(l.ctx, v8); err != nil {
		t.Fatal(err)
	}
	v9 := latest(9, 7)
	v10 := l.change(t, settings)
	if err := l.d.deploy(l.ctx, v9.ID); err != nil {
		t.Fatal(err)
	}
	l.release(t, v9.ID, ReleaseSuperseded)
	deploy(v10, ReleaseFailed)
	v11 := latest(11, 7)
	// Someone who cancels that leaves the cluster as it is, whatever ends after
	if _, err := l.store.Cancel(l.ctx, v11.ID); err != nil {
		t.Fatal(err)
	}
	deploy(l.change(t, settings), ReleaseFailed)
	latest(12, 0)
	// What nobody settled, a sweep does, once
	l.exec(t, `UPDATE service_settings SET astray = true WHERE service_id = $1`, l.svc.ID)
	for range 2 {
		if err := l.store.SettleAll(l.ctx); err != nil {
			t.Fatal(err)
		}
	}
	// One that the cluster takes, but whose image isn't built for it any more, fails for good
	l.exec(t, `UPDATE releases SET platforms = '{linux/s390x}' WHERE number = 13`)
	deploy(latest(13, 7).ID, ReleaseFailed)
	latest(13, 7)
}

// A release cut off part way, which a newer one then ran past, leaves nothing of itself rolling out
func TestSupersededSettles(t *testing.T) {
	settings := web("nginx:1.29")
	l := newLab(t, settings)
	if err := l.d.deploy(l.ctx, l.change(t, settings)); err != nil {
		t.Fatal(err)
	}
	v2 := l.change(t, settings)
	if err := l.d.deploy(l.cutOff(), v2); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: %v", err)
	}
	l.d.connect = unreached{}
	if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, v2)); !ok {
		t.Fatal("it didn't wait")
	}
	// v3 has its turn first, which v2 still being there leaves to it to settle
	v3 := l.change(t, settings)
	l.exec(t, `UPDATE releases SET status = 'failed', started_at = now(), finished_at = now() WHERE id = $1`, v3)
	if err := l.d.deploy(l.ctx, v2); err != nil {
		t.Fatal(err)
	}
	l.release(t, v2, ReleaseSuperseded)
	if got, _ := l.store.Get(l.ctx, l.svc.ID); got.Latest.Number != 4 || !got.Latest.PutsBack || got.Latest.RedeployOfNumber != 1 {
		t.Errorf("latest %+v", got.Latest)
	}
}

// A port on every node that the release that failed had closed opens at another once the live one goes back
func TestGoBackOpensAnotherNodePort(t *testing.T) {
	settings := web("nginx:1.29")
	settings.Ports[0].OnNodes = true
	l := newLab(t, settings)
	last := int32(31000)
	l.c.PrependReactor("patch", "services", func(a k8stesting.Action) (bool, runtime.Object, error) {
		handled, obj, err := k8stesting.ObjectReaction(l.c.Tracker())(a)
		if svc, ok := obj.(*corev1.Service); ok && err == nil && svc.Spec.Type == corev1.ServiceTypeNodePort && svc.Spec.Ports[0].NodePort == 0 {
			last++
			svc.Spec.Ports[0].NodePort = last
			err = l.c.Tracker().Update(a.GetResource(), svc, svc.Namespace, metav1.UpdateOptions{FieldManager: "kube-apiserver"})
		}
		return handled, obj, err
	})
	live := func(number, port int) {
		t.Helper()
		got, err := l.store.Get(l.ctx, l.svc.ID)
		if err != nil || got.Live.Number != number || got.Live.NodePorts[80] != port {
			t.Fatalf("v%d is live, at %v, %v; want v%d at %d", got.Live.Number, got.Live.NodePorts, err, number, port)
		}
	}
	if err := l.d.deploy(l.ctx, l.change(t, settings)); err != nil {
		t.Fatal(err)
	}
	live(1, 31001)
	// v2 is cancelled once it has closed the port, but not all else it doesn't have
	settings.Ports = []Port{{Number: 80}}
	v2 := l.change(t, settings)
	l.c.PrependReactor("delete", "networkpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		if _, err := l.store.Cancel(l.ctx, v2); err != nil {
			t.Error(err)
		}
		return true, nil, errors.New("connection reset by peer")
	})
	if err := l.d.deploy(l.ctx, v2); err != nil {
		t.Fatal(err)
	}
	if v := l.release(t, v2, ReleaseCancelled); len(v.NodePorts) > 0 {
		t.Errorf("v2 has node ports %v", v.NodePorts)
	}
	live(1, 31002)
	// One that fails with a port of its own open changes nothing of the live one's
	settings.Ports = []Port{{Number: 80, OnNodes: true}, {Number: 81, OnNodes: true}}
	l.stuck = []string{"3"}
	if err := l.d.deploy(l.ctx, l.change(t, settings)); err != nil {
		t.Fatal(err)
	}
	live(1, 31002)
	if got, _ := l.store.Get(l.ctx, l.svc.ID); len(got.Live.NodePorts) != 1 {
		t.Errorf("v1 has node ports %v", got.Live.NodePorts)
	}
}

// Going back that the cluster won't take in time is left to a release of its own
func TestGoBackLater(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	if err := l.d.deploy(l.ctx, l.change(t, web("nginx:1.29"))); err != nil {
		t.Fatal(err)
	}
	l.stuck = []string{"2"}
	refuse := true
	l.c.PrependReactor("patch", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		back := !strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), `"`+releaseAnnotation+`":"2"`)
		return refuse && back, nil, errors.New("connection reset by peer")
	})
	// Minutes pass with every look
	now := time.Now()
	l.d.now = func() time.Time { now = now.Add(time.Second); return now }
	id := l.change(t, web("nginx:1.30"))
	l.d.backFor = 50 * time.Millisecond
	if err := l.d.deploy(l.ctx, id); err != nil {
		t.Fatal(err)
	}
	l.release(t, id, ReleaseFailed)
	if said := l.said(id); count(said, "Velrod puts v1 back once the cluster takes it, as a release of its own.") != 1 {
		t.Errorf("log %q", said)
	}
	got, _ := l.store.Get(l.ctx, l.svc.ID)
	if got.Latest.Number != 3 || !got.Latest.PutsBack || got.Live.Number != 1 {
		t.Fatalf("latest %+v", got.Latest)
	}
	if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, got.Latest.ID)); !ok {
		t.Error("it didn't wait for the cluster to take it")
	}
	l.release(t, got.Latest.ID, ReleaseQueued)
	refuse = false
	if err := l.d.deploy(l.ctx, got.Latest.ID); err != nil {
		t.Fatal(err)
	}
	l.release(t, got.Latest.ID, ReleaseLive)
}

// A try that's gone on for as long as one may leaves the rest to the next, with nothing done twice
func TestDeployHandsOver(t *testing.T) {
	settings := web("nginx:1.29")
	settings.PreDeploy = "./migrate up"
	l := newLab(t, settings)
	id := l.change(t, settings)
	l.running, l.d.tryFor = true, 100*time.Millisecond
	if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, id)); !ok {
		t.Fatal("it didn't leave the rest to another try")
	}
	l.release(t, id, ReleaseDeploying)
	l.running, l.d.tryFor = false, time.Minute
	if err := l.d.deploy(l.ctx, id); err != nil {
		t.Fatal(err)
	}
	l.release(t, id, ReleaseLive)
	if said := l.said(id); count(said, "Running the pre-deploy command") != 1 || count(said, "Carrying on with v1") != 1 || count(said, "stopping") != 0 {
		t.Errorf("log %q", said)
	}
	if l.reads != 1 {
		t.Errorf("read the image %d times", l.reads)
	}
}

// Deploying an earlier release again takes nothing from its registry, which may be out of reach by then
func TestRedeployReadsNothing(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	first := l.change(t, web("nginx:1.29"))
	if err := l.d.deploy(l.ctx, first); err != nil {
		t.Fatal(err)
	}
	l.d.images.(*readable).err = errors.New("the registry didn't answer in time")
	again, err := l.store.Redeploy(l.ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.d.deploy(l.ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if r := l.release(t, again.ID, ReleaseLive); l.reads != 1 || !strings.HasSuffix(r.Image, "@sha256:aaa") || len(r.Platforms) == 0 {
		t.Errorf("read the image %d times, to run %s, built for %v", l.reads, r.Image, r.Platforms)
	}
}

// A deploy that worked is recorded even when the database is away for a moment as it ends
func TestDeployRecordsLater(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	id := l.change(t, web("nginx:1.29"))
	l.exec(t, `CREATE FUNCTION away() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF (SELECT last_value FROM tries) < 3 THEN PERFORM nextval('tries'); RAISE 'the database is away'; END IF; RETURN NEW; END $$`)
	l.exec(t, `CREATE SEQUENCE tries MINVALUE 0`)
	l.exec(t, `CREATE TRIGGER away BEFORE INSERT ON service_events FOR EACH ROW EXECUTE FUNCTION away()`)
	if err := l.d.deploy(l.ctx, id); err != nil {
		t.Fatal(err)
	}
	l.release(t, id, ReleaseLive)
}

// Nothing changes a cluster's services while it's upgraded or rolled back
func TestDeployWaitsForTheCluster(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	first := l.change(t, web("nginx:1.29"))
	if err := l.d.deploy(l.ctx, first); err != nil {
		t.Fatal(err)
	}
	cluster := l.svc.Environment.ClusterID
	id := l.change(t, web("nginx:1.30"))
	busy := func(want error) {
		t.Helper()
		for range 2 {
			if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, id)); !ok {
				t.Error("the deploy didn't wait")
			}
		}
		l.release(t, id, ReleaseQueued)
		if said := l.said(id); !slices.Equal(said, []string{"Waiting for the cluster's upgrade, or its rollback, to finish."}) {
			t.Errorf("log %q", said)
		}
		if _, err := l.d.Stop(l.ctx, l.svc.ID); !errors.Is(err, ErrDeploying) && !errors.Is(err, want) {
			t.Errorf("stop: %v", err)
		}
	}
	l.exec(t, `INSERT INTO setup_runs (cluster_id, kind, from_release, to_release, mode) VALUES ($1, 'upgrade', '1.37.3', '1.37.4', 'one-at-a-time')`, cluster)
	busy(scope.ErrUpgrading)
	l.exec(t, `UPDATE setup_runs SET status = 'done'`)
	l.exec(t, `INSERT INTO rollbacks (cluster_id, step) VALUES ($1, 'upgrade')`, cluster)
	busy(scope.ErrRollingBack)
	if _, err := l.store.Cancel(l.ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Stop(l.ctx, l.svc.ID); !errors.Is(err, scope.ErrRollingBack) {
		t.Errorf("stop while the cluster's rolled back: %v", err)
	}
	if _, err := l.store.Delete(l.ctx, l.svc.ID); err != nil {
		t.Fatal(err)
	}
	remove := func() error {
		return NewDeleteWorker(l.d).Work(l.ctx, &river.Job[DeleteArgs]{Args: DeleteArgs{ServiceID: l.svc.ID}})
	}
	if _, ok := errors.AsType[*river.JobSnoozeError](remove()); !ok {
		t.Error("the deletion didn't wait")
	}
	l.exec(t, `UPDATE rollbacks SET status = 'done'`)
	if err := remove(); err != nil {
		t.Fatal(err)
	}
}

// Going back puts the live release back whatever stopped its replicas before, and closes what the one that failed had
// open whatever becomes of them
func TestGoBackWithOldRestarts(t *testing.T) {
	settings := web("nginx:1.29")
	l := newLab(t, settings)
	first := l.change(t, settings)
	if err := l.d.deploy(l.ctx, first); err != nil {
		t.Fatal(err)
	}
	stopped := &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}
	old := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-old", Namespace: "shop-production", Labels: map[string]string{serviceLabel: l.svc.ID.String()},
		Annotations: map[string]string{releaseAnnotation: "1"}}, Spec: corev1.PodSpec{NodeName: "w-1"},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 4, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				LastTerminationState: corev1.ContainerState{Terminated: stopped}}}}}
	if err := l.c.Tracker().Add(old); err != nil {
		t.Fatal(err)
	}
	settings.Ports = []Port{{Number: 80}, {Number: 8080, OnNodes: true}}
	l.stuck = []string{"2"}
	second := l.change(t, settings)
	if err := l.d.deploy(l.ctx, second); err != nil {
		t.Fatal(err)
	}
	l.release(t, second, ReleaseFailed)
	if said := l.said(second); count(said, "v1 is live again") != 1 || count(said, "didn't come back") != 0 {
		t.Errorf("log %q", said)
	}

	// Now it stops anew as v3 fails, so it doesn't come back, but nothing v3 opened stays open
	l.stuck = []string{"3"}
	l.c.PrependReactor("patch", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), `"`+releaseAnnotation+`":"1"`) {
			old.Status.ContainerStatuses[0].RestartCount = 5
			return false, nil, l.c.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), old, "shop-production")
		}
		return false, nil, nil
	})
	third := l.change(t, settings)
	if err := l.d.deploy(l.ctx, third); err != nil {
		t.Fatal(err)
	}
	if said := l.said(third); count(said, "v1 didn't come back: It ran out of memory") != 1 {
		t.Errorf("log %q", said)
	}
	if have := objectNames(t, l.c, "shop-production"); slices.Contains(have, "Service/api--nodes") || slices.Contains(have, "NetworkPolicy/api--nodes") {
		t.Errorf("still open on nodes: %v", have)
	}
}

// told is Namespaces that keeps what it was asked, and answers fail
type told struct {
	prepared
	asked *[]string
	fail  error
}

func (n told) Delete(_ context.Context, _ clusters.Cluster, env projects.Environment) error {
	*n.asked = append(*n.asked, "wait for "+env.Namespace+" to go")
	return n.fail
}

func (n told) Discard(_ context.Context, _ clusters.Cluster, env projects.Environment) error {
	*n.asked = append(*n.asked, "delete "+env.Namespace)
	return n.fail
}

// What was deleted since the backup goes before anything's put back, as what was made since can have its name
func TestPutBackDeletesFirst(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	since := time.Now().Add(-time.Hour)
	if err := l.d.deploy(l.ctx, l.change(t, web("nginx:1.29"))); err != nil {
		t.Fatal(err)
	}
	cluster := l.svc.Environment.ClusterID
	// Of two projects deleted since, another has the namespace of one by now
	for _, namespace := range []string{"shop-production", "blog-production"} {
		l.exec(t, `INSERT INTO removed_workloads (cluster_id, environment_id, namespace) VALUES ($1, $2, $3)`, cluster, uuid.New(), namespace)
	}
	asked := time.Now()
	latest := func() int {
		got, err := l.store.Get(l.ctx, l.svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Latest.Number
	}
	var said []string
	l.d.namespaces = told{asked: &said, fail: errors.New("still going")}
	if err := l.d.putBack(l.ctx, cluster, since, asked); err == nil || latest() != 1 {
		t.Errorf("with a namespace still there: %v, and v%d is queued", err, latest())
	}
	if want := []string{"wait for shop-production to go", "delete blog-production"}; !slices.Equal(said, want) {
		t.Errorf("asked to %q, want %q", said, want)
	}
	l.d.namespaces = told{asked: &said}
	if err := l.d.putBack(l.ctx, cluster, since, asked); err != nil || latest() != 2 {
		t.Errorf("once they went: %v, and v%d is the latest", err, latest())
	}
}

// gone is Namespaces whose namespace the cluster doesn't have, or someone else has by now
type gone struct{ prepared }

func (gone) Admit(context.Context, clusters.Cluster, projects.Project, projects.Environment) (bool, error) {
	return false, nil
}

// Rolling a cluster's upgrade back undoes what its services did since, so Velrod does it again, once
func TestPutBack(t *testing.T) {
	settings := web("nginx:1.29")
	settings.PreDeploy = "./migrate up"
	l := newLab(t, settings)
	first := l.change(t, settings)
	if err := l.d.deploy(l.ctx, first); err != nil {
		t.Fatal(err)
	}
	add := func(name string) Service {
		t.Helper()
		svc, err := l.store.Create(l.ctx, l.svc.ProjectID, New{Name: name, Settings: web("nginx:1.29"), Deploy: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.d.deploy(l.ctx, svc.Latest.ID); err != nil {
			t.Fatal(err)
		}
		return svc
	}
	before, admin := add("Before"), add("Old admin")
	l.exec(t, `UPDATE releases SET finished_at = now() - interval '2 days'`)
	l.exec(t, `UPDATE service_events SET at = now() - interval '2 days'`)
	since := time.Now().Add(-24 * time.Hour)
	// Since the backup, API went to v2 and was stopped, and Old admin was deleted, whose objects the rollback brings back
	second := l.change(t, settings)
	if err := l.d.deploy(l.ctx, second); err != nil {
		t.Fatal(err)
	}
	l.exec(t, `UPDATE service_settings SET stopped = true WHERE service_id = $1`, l.svc.ID)
	if err := l.store.forget(l.ctx, admin.ID); err != nil {
		t.Fatal(err)
	}

	// Tried twice, as after an error, it puts each back once
	asked := time.Now()
	for range 2 {
		if err := l.d.putBack(l.ctx, l.svc.Environment.ClusterID, since, asked); err != nil {
			t.Fatal(err)
		}
	}
	if have := objectNames(t, l.c, "shop-production"); slices.Contains(have, "Deployment/old-admin") || !slices.Contains(have, "Deployment/before") {
		t.Errorf("left %v", have)
	}
	if got, _ := l.store.Get(l.ctx, before.ID); got.Latest.Number != 1 {
		t.Errorf("Before, unchanged since, got v%d", got.Latest.Number)
	}
	got, _ := l.store.Get(l.ctx, l.svc.ID)
	if got.Latest.Number != 3 || got.Latest.RedeployOfNumber != 2 || !got.Latest.PutsBack {
		t.Fatalf("latest %+v", got.Latest)
	}
	l.c.ClearActions()
	if err := l.d.deploy(l.ctx, got.Latest.ID); err != nil {
		t.Fatal(err)
	}
	l.release(t, got.Latest.ID, ReleaseLive)
	if got, _ = l.store.Get(l.ctx, l.svc.ID); !got.Stopped {
		t.Error("a stopped service was started")
	}
	obj, err := l.c.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("deployments"), "shop-production", "api")
	if err != nil || *obj.(*appsv1.Deployment).Spec.Replicas != 0 {
		t.Errorf("it runs replicas: %v", err)
	}
	for _, a := range l.c.Actions() {
		if a.GetVerb() == "patch" && a.GetResource().Resource == "jobs" {
			t.Error("its pre-deploy command ran again")
		}
	}
	// Even tried again after that's live
	if err := l.d.putBack(l.ctx, l.svc.Environment.ClusterID, since, asked); err != nil {
		t.Fatal(err)
	}
	if got, _ := l.store.Get(l.ctx, l.svc.ID); got.Latest.Number != 3 {
		t.Errorf("put back twice, as v%d", got.Latest.Number)
	}
	if events, _ := l.store.Events(l.ctx, l.svc.ID, 1); events[0].Message != "Put v2 back, as v3." {
		t.Errorf("event %q", events[0].Message)
	}

	// A service whose namespace is someone else's by now has nothing left to delete
	l.d.namespaces = gone{}
	l.c.ClearActions()
	if _, err := l.store.Delete(l.ctx, before.ID); err != nil {
		t.Fatal(err)
	}
	if err := NewDeleteWorker(l.d).Work(l.ctx, &river.Job[DeleteArgs]{Args: DeleteArgs{ServiceID: before.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.store.Get(l.ctx, before.ID); !errors.Is(err, ErrNotFound) || len(l.c.Actions()) != 0 {
		t.Errorf("after deleting it: %v, %d requests", err, len(l.c.Actions()))
	}
}

// Rolling a cluster back undoes a stop from before what the service's feed keeps
func TestPutBackRemembersStops(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	if err := l.d.deploy(l.ctx, l.change(t, web("nginx:1.29"))); err != nil {
		t.Fatal(err)
	}
	l.exec(t, `UPDATE releases SET finished_at = now() - interval '60 days'`)
	l.c.PrependReactor("*", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return a.GetSubresource() == "scale", &autoscalingv1.Scale{}, nil
	})
	at := func(days int) time.Time { return time.Now().AddDate(0, 0, -days) }
	act := func(days int, do func(context.Context, uuid.UUID) (Service, error)) {
		t.Helper()
		l.d.now = func() time.Time { return at(days) }
		if _, err := do(l.ctx, l.svc.ID); err != nil {
			t.Fatal(err)
		}
	}
	latest := func(since time.Time, want int) {
		t.Helper()
		if err := l.store.undone(l.ctx, l.svc.Environment.ClusterID, since, time.Now()); err != nil {
			t.Fatal(err)
		}
		if got, _ := l.store.Get(l.ctx, l.svc.ID); got.Latest.Number != want {
			t.Errorf("rolled back to %s ago, latest is v%d, want v%d", time.Since(since).Round(time.Hour), got.Latest.Number, want)
		}
	}
	act(40, l.d.Stop)
	// What's after lets go of the stop in the feed, and stopping it once more changes nothing
	act(1, l.d.Stop)
	if events, _ := l.store.Events(l.ctx, l.svc.ID, 10); len(events) != 2 {
		t.Errorf("events %+v", events)
	}
	latest(at(30), 1)
	latest(at(50), 2)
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
