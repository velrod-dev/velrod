package services

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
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
	// render is the object that runs so many replicas of the template at the target, with the release's annotations it has
	render(t target, replicas int, template *corev1ac.PodTemplateSpecApplyConfiguration) workloadObject
	// overlaps reports whether a rollout runs the old replicas beside the new, so there are always some to answer
	overlaps() bool
	get(ctx context.Context, c kubernetes.Interface, namespace, name string) (workload, error)
	// patch changes it as the field manager
	patch(ctx context.Context, c kubernetes.Interface, namespace, name, patch, manager string) error
	scales(c kubernetes.Interface, namespace string) scaler
	// waitsFor reports whether its controller waits for the Pod, one of its replicas, to be ready before it replaces it, for
	// good when it never is
	waitsFor(p *corev1.Pod) bool
	// patience is how long a replica may take to start, and how long a rollout may get no further before Velrod gives up
	patience() (start, stall time.Duration)
}

// workloadObject is an object of a kind, as a release renders it. Applied, its counts are still of the release before.
type workloadObject interface {
	apply(ctx context.Context, c kubernetes.Interface) (workload, error)
}

// scaler reads and sets how many replicas workloads of a kind run, as kubectl scale does.
type scaler interface {
	GetScale(ctx context.Context, name string, o metav1.GetOptions) (*autoscalingv1.Scale, error)
	UpdateScale(ctx context.Context, name string, s *autoscalingv1.Scale, o metav1.UpdateOptions) (*autoscalingv1.Scale, error)
}

// runsAs is the kind of workload that runs a service with the settings: one with volumes never has two replicas on them.
func (s Settings) runsAs() workloadKind {
	if len(s.Mounts) > 0 {
		return statefulSets{}
	}
	return deployments{}
}

// restart replaces each of the service's replicas with a new one of the same release, as kubectl rollout restart does.
func restart(ctx context.Context, c kubernetes.Interface, k workloadKind, namespace, name string, service uuid.UUID, at time.Time) error {
	if err := k.patch(ctx, c, namespace, name,
		fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`, restartedAnnotation, at.UTC().Format(time.RFC3339)), restartManager); err != nil {
		return err
	}
	pods, err := c.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: serviceLabel + "=" + service.String()})
	if err != nil {
		return err
	}
	for i := range pods.Items {
		if _, err := unstick(ctx, c, k, &pods.Items[i]); err != nil {
			return err
		}
	}
	return nil
}

// unstick deletes a replica that's to be replaced, and reports whether it did, when its controller would first wait for it
// to be ready and it isn't (kubernetes.io/docs/concepts/workloads/controllers/statefulset, "Forced rollback", checked
// 2026-12-25).
func unstick(ctx context.Context, c kubernetes.Interface, k workloadKind, p *corev1.Pod) (bool, error) {
	if p.DeletionTimestamp != nil || podReady(p) || !k.waitsFor(p) {
		return false, nil
	}
	err := c.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(p.UID))})
	// Gone already, or another has its name by now
	if k8serrors.IsNotFound(err) || k8serrors.IsConflict(err) {
		return false, nil
	}
	return err == nil, err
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

func (deployments) overlaps() bool { return true }

func (deployments) render(t target, replicas int, template *corev1ac.PodTemplateSpecApplyConfiguration) workloadObject {
	return deployment{appsv1ac.Deployment(t.hostname, t.namespace).WithLabels(t.labels()).WithAnnotations(template.Annotations).
		WithSpec(appsv1ac.DeploymentSpec().
			WithReplicas(int32(replicas)).
			WithRevisionHistoryLimit(3).
			WithMinReadySeconds(5).
			WithProgressDeadlineSeconds(600).
			WithStrategy(appsv1ac.DeploymentStrategy().WithType(appsv1.RollingUpdateDeploymentStrategyType).
				WithRollingUpdate(appsv1ac.RollingUpdateDeployment().
					WithMaxSurge(intstr.FromString("25%")).
					WithMaxUnavailable(intstr.FromInt32(0)))).
			WithSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector())).
			WithTemplate(template))}
}

type deployment struct {
	*appsv1ac.DeploymentApplyConfiguration
}

func (o deployment) apply(ctx context.Context, c kubernetes.Interface) (workload, error) {
	d, err := c.AppsV1().Deployments(*o.Namespace).Apply(ctx, o.DeploymentApplyConfiguration, applyOptions)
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

func (deployments) waitsFor(*corev1.Pod) bool { return false }

// Kubernetes itself ends a Deployment's rollout after 10 minutes without progress, first while it keeps time
func (deployments) patience() (start, stall time.Duration) { return 5 * time.Minute, 12 * time.Minute }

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

// statefulSets run services with volumes, one replica each: the old stops before the new starts, and while its node is out of
// reach none does, so no two ever write to a volume at once.
type statefulSets struct{}

func (statefulSets) kind() string { return "StatefulSet" }

func (statefulSets) overlaps() bool { return false }

func (statefulSets) render(t target, replicas int, template *corev1ac.PodTemplateSpecApplyConfiguration) workloadObject {
	return statefulSet{appsv1ac.StatefulSet(t.hostname, t.namespace).WithLabels(t.labels()).WithAnnotations(template.Annotations).
		WithSpec(appsv1ac.StatefulSetSpec().
			WithReplicas(int32(replicas)).
			WithServiceName(t.hostname).
			WithRevisionHistoryLimit(3).
			WithMinReadySeconds(5).
			WithSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector())).
			WithTemplate(template))}
}

type statefulSet struct {
	*appsv1ac.StatefulSetApplyConfiguration
}

func (o statefulSet) apply(ctx context.Context, c kubernetes.Interface) (workload, error) {
	s, err := c.AppsV1().StatefulSets(*o.Namespace).Apply(ctx, o.StatefulSetApplyConfiguration, applyOptions)
	if err != nil {
		return workload{}, err
	}
	return ofStatefulSet(s), nil
}

func (statefulSets) get(ctx context.Context, c kubernetes.Interface, namespace, name string) (workload, error) {
	s, err := c.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return workload{}, err
	}
	return ofStatefulSet(s), nil
}

func (statefulSets) patch(ctx context.Context, c kubernetes.Interface, namespace, name, patch, manager string) error {
	_, err := c.AppsV1().StatefulSets(namespace).Patch(ctx, name, types.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: manager})
	return err
}

func (statefulSets) scales(c kubernetes.Interface, namespace string) scaler {
	return c.AppsV1().StatefulSets(namespace)
}

func (statefulSets) waitsFor(p *corev1.Pod) bool {
	owner := metav1.GetControllerOf(p)
	return owner != nil && owner.Kind == "StatefulSet"
}

// A database may go through its log as it starts, for longer the more it had to write: stopped part way, it would begin again.
// Both are within a try at a deploy, whose next begins to count anew
func (statefulSets) patience() (start, stall time.Duration) {
	return 40 * time.Minute, 42 * time.Minute
}

func ofStatefulSet(s *appsv1.StatefulSet) workload {
	st := s.Status
	return workload{release: releaseOf(s), settled: s.Generation <= st.ObservedGeneration, want: wanted(s.Spec.Replicas),
		replicas: int(st.Replicas), updated: int(st.UpdatedReplicas), ready: int(st.ReadyReplicas), available: int(st.AvailableReplicas)}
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
