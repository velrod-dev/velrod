package services

import (
	"context"
	"fmt"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// workload is what runs a service's replicas in its cluster, as its controller last reported it, whatever kind of object
// it is.
type workload struct {
	// release is the number of the release it was last applied for
	release int
	// settled is whether the counts are of its latest change
	settled bool
	// want is how many replicas it should run. The rest count those it does: all of them, those of its latest template,
	// those ready and those available
	want, replicas, updated, ready, available int
	// timedOut is how its rollout ran out of time, nil while it hasn't
	timedOut *timedOut
}

// timedOut is a rollout that ran out of the time Kubernetes gives it: when it said so last, and why.
type timedOut struct {
	at      time.Time
	message string
}

// workloadKind is a kind of object that runs services' replicas.
type workloadKind interface {
	kind() string
	// apply applies the one o has, and returns it, its counts still of the release before
	apply(ctx context.Context, c kubernetes.Interface, o objects) (workload, error)
	get(ctx context.Context, c kubernetes.Interface, namespace, name string) (workload, error)
	// patch changes it as the field manager
	patch(ctx context.Context, c kubernetes.Interface, namespace, name, patch, manager string) error
	scales(c kubernetes.Interface, namespace string) scaler
}

// scaler reads and sets how many replicas workloads of a kind run, as kubectl scale does.
type scaler interface {
	GetScale(ctx context.Context, name string, o metav1.GetOptions) (*autoscalingv1.Scale, error)
	UpdateScale(ctx context.Context, name string, s *autoscalingv1.Scale, o metav1.UpdateOptions) (*autoscalingv1.Scale, error)
}

// runsAs is the kind of workload that runs a service with the settings.
func (s Settings) runsAs() workloadKind { return deployments{} }

// restart replaces each of the workload's replicas with a new one of the same release, as kubectl rollout restart does.
func restart(ctx context.Context, c kubernetes.Interface, k workloadKind, namespace, name string, at time.Time) error {
	return k.patch(ctx, c, namespace, name,
		fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`, restartedAnnotation, at.UTC().Format(time.RFC3339)), restartManager)
}

// scale sets how many replicas the workload runs.
func scale(ctx context.Context, c kubernetes.Interface, k workloadKind, namespace, name string, replicas int) error {
	scales := k.scales(c, namespace)
	s, err := scales.GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	s.Spec.Replicas = int32(replicas)
	_, err = scales.UpdateScale(ctx, name, s, metav1.UpdateOptions{FieldManager: scaleManager})
	return err
}

// deployments run services whose replicas can run side by side, old and new.
type deployments struct{}

func (deployments) kind() string { return "Deployment" }

func (deployments) apply(ctx context.Context, c kubernetes.Interface, o objects) (workload, error) {
	d, err := c.AppsV1().Deployments(*o.deployment.Namespace).Apply(ctx, o.deployment, applyOptions)
	if err != nil {
		return workload{}, err
	}
	return ofDeployment(d), nil
}

func (deployments) get(ctx context.Context, c kubernetes.Interface, namespace, name string) (workload, error) {
	d, err := c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return workload{}, err
	}
	return ofDeployment(d), nil
}

func (deployments) patch(ctx context.Context, c kubernetes.Interface, namespace, name, patch, manager string) error {
	_, err := c.AppsV1().Deployments(namespace).Patch(ctx, name, types.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: manager})
	return err
}

func (deployments) scales(c kubernetes.Interface, namespace string) scaler {
	return c.AppsV1().Deployments(namespace)
}

func ofDeployment(d *appsv1.Deployment) workload {
	st := d.Status
	w := workload{release: releaseOf(d), settled: d.Generation <= st.ObservedGeneration, want: wanted(d.Spec.Replicas),
		replicas: int(st.Replicas), updated: int(st.UpdatedReplicas), ready: int(st.ReadyReplicas), available: int(st.AvailableReplicas)}
	for _, c := range st.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Reason == "ProgressDeadlineExceeded" {
			w.timedOut = &timedOut{c.LastUpdateTime.Time, c.Message}
		}
	}
	return w
}

// releaseOf is the number of the release the object is of, 0 for none.
func releaseOf(o metav1.Object) int {
	n, _ := strconv.Atoi(o.GetAnnotations()[releaseAnnotation])
	return n
}

// wanted is how many replicas a workload's spec asks for, 1 unless it says.
func wanted(replicas *int32) int {
	if replicas == nil {
		return 1
	}
	return int(*replicas)
}
