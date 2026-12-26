package services

import (
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// While a deploy takes a service from one kind of workload to the other, its status is the newer release's
func TestWorkloadsOf(t *testing.T) {
	release := func(number string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: "api", Annotations: map[string]string{releaseAnnotation: number}}
	}
	dep := &appsv1.Deployment{ObjectMeta: release("3"), Spec: appsv1.DeploymentSpec{Replicas: new(int32(2))}, Status: appsv1.DeploymentStatus{ReadyReplicas: 2}}
	set := &appsv1.StatefulSet{ObjectMeta: release("4"), Status: appsv1.StatefulSetStatus{ReadyReplicas: 1}}
	var deps []*appsv1.Deployment
	var sets []*appsv1.StatefulSet
	var fails error
	list := workloadsOf(func(labels.Selector) ([]*appsv1.Deployment, error) { return deps, nil },
		func(labels.Selector) ([]*appsv1.StatefulSet, error) { return sets, fails })
	first := func() int {
		t.Helper()
		got, err := list(labels.Everything())
		if err != nil || len(got) != len(deps)+len(sets) {
			t.Fatalf("%+v, %v", got, err)
		}
		if len(got) == 0 {
			return 0
		}
		return got[0].release
	}
	if n := first(); n != 0 {
		t.Errorf("none, yet v%d", n)
	}
	deps = []*appsv1.Deployment{dep}
	if n := first(); n != 3 {
		t.Errorf("a Deployment alone: v%d", n)
	}
	sets = []*appsv1.StatefulSet{set}
	if n := first(); n != 4 {
		t.Errorf("gaining a volume: v%d", n)
	}
	dep.Annotations[releaseAnnotation] = "5"
	if n := first(); n != 5 {
		t.Errorf("losing it: v%d", n)
	}
	// Half the answer is none
	if fails = errors.New("not yet"); len(sets) == 1 {
		if got, err := list(labels.Everything()); err == nil || got != nil {
			t.Errorf("%+v, %v", got, err)
		}
	}
}
