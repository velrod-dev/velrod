package services

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
)

// setUp is a ClusterGetter of clusters that are set up, whatever their ID.
type setUp struct{}

func (setUp) Get(_ context.Context, id uuid.UUID) (clusters.Cluster, error) {
	return clusters.Cluster{ID: id, Name: "Lab", SetUp: true}, nil
}

// connected is a Connector to one fake API server.
type connected struct{ clients *fake.Clientset }

func (c connected) Connect(context.Context, clusters.Cluster, kube.Account) (*kube.Conn, error) {
	return &kube.Conn{Clients: c.clients}, nil
}

// leads records the ports a service's domains were led to, in order, and fails the first tries when told to.
type leads struct {
	ports []int
	fails int
}

func (l *leads) Lead(_ context.Context, _, _, _ uuid.UUID, port int, _ dynamic.Interface) error {
	if l.fails > 0 {
		l.fails--
		return errors.New("the cluster didn't answer")
	}
	l.ports = append(l.ports, port)
	return nil
}

func TestOperate(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "API", Settings: Settings{Image: "nginx:1.29", Ports: []Port{},
		CPU: 100, Memory: 64, Replicas: 3}, Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	replicas := int32(3)
	c := fake.NewClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop-production"},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas}})
	// The fake API server has no scale subresource, so this one reads and sets the Deployment's replicas, as Kubernetes does
	c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		d, err := c.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("deployments"), "shop-production", "api")
		if err != nil {
			return true, nil, err
		}
		return true, &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop-production"},
			Spec: autoscalingv1.ScaleSpec{Replicas: *d.(*appsv1.Deployment).Spec.Replicas}}, nil
	})
	c.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		s := a.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
		obj, _ := c.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("deployments"), "shop-production", "api")
		d := obj.(*appsv1.Deployment)
		d.Spec.Replicas = &s.Spec.Replicas
		return true, s, c.Tracker().Update(appsv1.SchemeGroupVersion.WithResource("deployments"), d, "shop-production")
	})
	d := NewDeployer(store, setUp{}, nil, connected{c}, nil, nil)
	want := func(n int32) {
		t.Helper()
		got, _ := c.AppsV1().Deployments("shop-production").Get(ctx, "api", metav1.GetOptions{})
		if *got.Spec.Replicas != n {
			t.Errorf("%d replicas, want %d", *got.Spec.Replicas, n)
		}
	}

	// One connection is all an action needs, as more could wait for each other's
	alone := store.pool.Config()
	alone.MaxConns = 1
	one, err := pgxpool.NewWithConfig(ctx, alone)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	d.store = NewStore(one, store.jobs, store.box)

	// Nothing's live while v1 is on its way
	if _, err := d.Restart(ctx, svc.ID); !errors.Is(err, ErrDeploying) {
		t.Errorf("restart while deploying: %v", err)
	}
	if _, err := store.begin(ctx, svc.Latest.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.finish(ctx, svc.Latest.ID, outcome{}); err != nil {
		t.Fatal(err)
	}

	// A restart changes the Pods' template, so every replica is replaced
	if _, err := d.Restart(ctx, svc.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := c.AppsV1().Deployments("shop-production").Get(ctx, "api", metav1.GetOptions{})
	if got.Spec.Template.Annotations[restartedAnnotation] == "" {
		t.Errorf("template annotations %v", got.Spec.Template.Annotations)
	}

	// The person who asked is gone as its replicas stop, which is recorded all the same
	asking, leave := context.WithCancel(ctx)
	leave()
	stopped, err := d.Stop(asking, svc.ID)
	if err != nil || !stopped.Stopped {
		t.Fatalf("stop = %+v, %v", stopped.Stopped, err)
	}
	want(0)
	if _, err := d.Restart(ctx, svc.ID); !errors.Is(err, ErrStopped) {
		t.Errorf("restart while stopped: %v", err)
	}
	started, err := d.Start(ctx, svc.ID)
	if err != nil || started.Stopped {
		t.Fatalf("start = %+v, %v", started.Stopped, err)
	}
	want(3)

	events, err := store.Events(ctx, svc.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, e := range events {
		said = append(said, e.Actor.Name+": "+e.Message)
	}
	if want := []string{"Ada: Started 3 replicas of v1.", "Ada: Stopped its replicas.", "Ada: Restarted its replicas.", "Ada: Deployed v1."}; !slices.Equal(said, want) {
		t.Errorf("events %q", said)
	}

	// v2 deploys on after v3, asked for meanwhile, is cancelled, so nothing else acts on it
	v2, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.begin(ctx, v2[0].ID); err != nil {
		t.Fatal(err)
	}
	v3, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
	if err != nil {
		t.Fatal(err)
	}
	if busy, _ := store.Get(ctx, svc.ID); busy.Latest.Number != 3 {
		t.Errorf("latest is v%d while v3 waits for v2", busy.Latest.Number)
	}
	if _, err := store.Cancel(ctx, v3[0].ID); err != nil {
		t.Fatal(err)
	}
	if busy, _ := store.Get(ctx, svc.ID); busy.Latest.Number != 2 || busy.Live.Number != 1 {
		t.Errorf("latest is v%d and live v%d, with v2 deploying", busy.Latest.Number, busy.Live.Number)
	}
	for name, act := range map[string]func(context.Context, uuid.UUID) (Service, error){"restart": d.Restart, "stop": d.Stop, "start": d.Start} {
		if _, err := act(ctx, svc.ID); !errors.Is(err, ErrDeploying) {
			t.Errorf("%s while v2 deploys: %v", name, err)
		}
	}

	// Events go after 30 days, whether or not another comes
	if _, err := pool.Exec(ctx, `UPDATE service_events SET at = now() - interval '31 days' WHERE service_id = $1 AND kind <> 'started'`, svc.ID); err != nil {
		t.Fatal(err)
	}
	if left, err := store.Events(ctx, svc.ID, 10); err != nil || len(left) != 1 || left[0].Kind != EventStarted {
		t.Errorf("after 31 days: %+v, %v", left, err)
	}

	draft, err := store.Create(ctx, svc.ProjectID, New{Name: "Draft", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stop(ctx, draft.ID); !errors.Is(err, ErrNotDeployed) {
		t.Errorf("stop of a service never deployed: %v", err)
	}
	if _, err := d.Stop(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("stop unknown: %v", err)
	}
}
