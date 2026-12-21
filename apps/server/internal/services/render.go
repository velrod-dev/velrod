package services

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	policyv1ac "k8s.io/client-go/applyconfigurations/policy/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/images"
)

// The labels and annotations Velrod reads back
const (
	serviceLabel      = "velrod.dev/service"
	releaseAnnotation = "velrod.dev/release"
)

// target is where a release runs, and what its cluster can do.
type target struct {
	project, environment, service uuid.UUID
	namespace, hostname           string
	// userNamespaces is whether every node can run Pods in user namespaces of their own
	userNamespaces bool
	// archs are the architectures the Pods may run on, when the image isn't built for every node's; nil means any
	archs []string
}

// spec is what a release renders from: its number and settings, its image pinned to its digest with the user it runs
// as, and its variables and login.
type spec struct {
	number    int
	settings  Settings
	image     string
	user      string
	variables map[string]string
	login     *images.Login
}

// objects are what a release renders as, in the order they're applied: what the Pods read, how they're reached, the
// Deployment that runs them, and the budget that keeps them up through drains.
type objects struct {
	secrets    []*corev1ac.SecretApplyConfiguration
	services   []*corev1ac.ServiceApplyConfiguration
	policies   []*networkingv1ac.NetworkPolicyApplyConfiguration
	deployment *appsv1ac.DeploymentApplyConfiguration
	budgets    []*policyv1ac.PodDisruptionBudgetApplyConfiguration
}

// labels are what each of the service's objects carries: the recommended ones, and its project, environment and
// service by ID, which survive renames.
func (t target) labels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       t.hostname,
		"app.kubernetes.io/instance":   t.hostname,
		"app.kubernetes.io/managed-by": "velrod",
		"velrod.dev/project":           t.project.String(),
		"velrod.dev/environment":       t.environment.String(),
		serviceLabel:                   t.service.String(),
	}
}

// selector picks the service's Pods, by its ID alone, as a Deployment's selector can never change.
func (t target) selector() map[string]string {
	return map[string]string{serviceLabel: t.service.String()}
}

// render is the release's objects. Every habit Velrod keeps is here: the image pinned, resources requested with a
// memory limit and no CPU limit, rollouts that keep the old replicas until the new are ready, health checks, a pause
// before stopping so traffic drains first, the Pod in its own user namespace with seccomp, no API token and no
// variables of other Services, replicas spread across nodes with a budget, and variables in an immutable Secret named
// by its content, so a change of them rolls out like any other.
func render(t target, r spec) objects {
	var o objects
	s := r.settings
	pod := corev1ac.PodSpec().
		WithAutomountServiceAccountToken(false).
		WithEnableServiceLinks(false).
		WithTerminationGracePeriodSeconds(30).
		WithSecurityContext(corev1ac.PodSecurityContext().WithSeccompProfile(corev1ac.SeccompProfile().WithType(corev1.SeccompProfileTypeRuntimeDefault)))
	if t.userNamespaces {
		pod.WithHostUsers(false)
	}
	container := corev1ac.Container().WithName(t.hostname).WithImage(r.image).
		WithResources(corev1ac.ResourceRequirements().
			WithRequests(corev1.ResourceList{
				corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(s.CPU), resource.DecimalSI),
				corev1.ResourceMemory: mebibytes(s.Memory),
			}).
			WithLimits(corev1.ResourceList{corev1.ResourceMemory: mebibytes(s.Memory)})).
		WithSecurityContext(containerSecurity(r.user))

	if len(r.variables) > 0 {
		secret := hashed(t, t.hostname+"-env", corev1.SecretTypeOpaque, variableData(r.variables))
		o.secrets = append(o.secrets, secret)
		container.WithEnvFrom(corev1ac.EnvFromSource().WithSecretRef(corev1ac.SecretEnvSource().WithName(*secret.Name)))
	}
	if r.login != nil {
		secret := hashed(t, t.hostname+"-pull", corev1.SecretTypeDockerConfigJson,
			map[string][]byte{corev1.DockerConfigJsonKey: dockerConfig(r.image, *r.login)})
		o.secrets = append(o.secrets, secret)
		pod.WithImagePullSecrets(corev1ac.LocalObjectReference().WithName(*secret.Name))
	}

	if len(s.Ports) > 0 {
		private := corev1ac.ServiceSpec().WithType(corev1.ServiceTypeClusterIP).WithSelector(t.selector())
		onNodes := corev1ac.ServiceSpec().WithType(corev1.ServiceTypeNodePort).WithSelector(t.selector())
		open := networkingv1ac.NetworkPolicySpec().WithPodSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector())).
			WithPolicyTypes(networkingv1.PolicyTypeIngress)
		anyOnNodes := false
		for _, p := range s.Ports {
			name, number := "port-"+strconv.Itoa(p.Number), int32(p.Number)
			container.WithPorts(corev1ac.ContainerPort().WithName(name).WithContainerPort(number).WithProtocol(corev1.ProtocolTCP))
			port := corev1ac.ServicePort().WithName(name).WithPort(number).WithTargetPort(intstr.FromInt32(number)).WithProtocol(corev1.ProtocolTCP)
			private.WithPorts(port)
			if p.OnNodes {
				anyOnNodes = true
				onNodes.WithPorts(corev1ac.ServicePort().WithName(name).WithPort(number).WithTargetPort(intstr.FromInt32(number)).WithProtocol(corev1.ProtocolTCP))
				// From anywhere: the namespace's own policy lets in only its Pods
				open.WithIngress(networkingv1ac.NetworkPolicyIngressRule().
					WithPorts(networkingv1ac.NetworkPolicyPort().WithProtocol(corev1.ProtocolTCP).WithPort(intstr.FromInt32(number))))
			}
		}
		o.services = append(o.services, corev1ac.Service(t.hostname, t.namespace).WithLabels(t.labels()).WithSpec(private))
		if anyOnNodes {
			o.services = append(o.services, corev1ac.Service(t.hostname+"-nodes", t.namespace).WithLabels(t.labels()).WithSpec(onNodes))
			o.policies = append(o.policies, networkingv1ac.NetworkPolicy(t.hostname+"-nodes", t.namespace).WithLabels(t.labels()).WithSpec(open))
		}

		// Checks on the first port: of its HTTP path when it has one, else that it takes connections. Startup has five
		// minutes to pass, then readiness gates traffic; nothing restarts a replica that fails one
		first := intstr.FromInt32(int32(s.Ports[0].Number))
		check := func() *corev1ac.ProbeApplyConfiguration {
			if s.Health != "" {
				return corev1ac.Probe().WithHTTPGet(corev1ac.HTTPGetAction().WithPath(s.Health).WithPort(first))
			}
			return corev1ac.Probe().WithTCPSocket(corev1ac.TCPSocketAction().WithPort(first))
		}
		container.
			WithStartupProbe(check().WithPeriodSeconds(5).WithTimeoutSeconds(3).WithFailureThreshold(60)).
			WithReadinessProbe(check().WithPeriodSeconds(5).WithTimeoutSeconds(3).WithFailureThreshold(3)).
			// Endpoints stop sending it traffic before it's told to stop
			WithLifecycle(corev1ac.Lifecycle().WithPreStop(corev1ac.LifecycleHandler().WithSleep(corev1ac.SleepAction().WithSeconds(5))))
	}

	if s.Replicas >= 2 {
		pod.WithTopologySpreadConstraints(corev1ac.TopologySpreadConstraint().
			WithMaxSkew(1).WithTopologyKey(corev1.LabelHostname).WithWhenUnsatisfiable(corev1.ScheduleAnyway).
			WithLabelSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector())).
			WithMatchLabelKeys(appsv1.DefaultDeploymentUniqueLabelKey))
		o.budgets = append(o.budgets, policyv1ac.PodDisruptionBudget(t.hostname, t.namespace).WithLabels(t.labels()).
			WithSpec(policyv1ac.PodDisruptionBudgetSpec().
				WithMaxUnavailable(intstr.FromInt32(1)).
				WithUnhealthyPodEvictionPolicy(policyv1.AlwaysAllow).
				WithSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector()))))
	}
	if t.archs != nil {
		pod.WithAffinity(corev1ac.Affinity().WithNodeAffinity(corev1ac.NodeAffinity().
			WithRequiredDuringSchedulingIgnoredDuringExecution(corev1ac.NodeSelector().WithNodeSelectorTerms(
				corev1ac.NodeSelectorTerm().WithMatchExpressions(corev1ac.NodeSelectorRequirement().
					WithKey(corev1.LabelArchStable).WithOperator(corev1.NodeSelectorOpIn).WithValues(t.archs...))))))
	}

	release := map[string]string{releaseAnnotation: strconv.Itoa(r.number)}
	podLabels := t.labels()
	if tag := tagOf(r.image); tag != "" && len(validation.IsValidLabelValue(tag)) == 0 {
		podLabels["app.kubernetes.io/version"] = tag
	}
	o.deployment = appsv1ac.Deployment(t.hostname, t.namespace).WithLabels(t.labels()).WithAnnotations(release).
		WithSpec(appsv1ac.DeploymentSpec().
			WithReplicas(int32(s.Replicas)).
			WithRevisionHistoryLimit(3).
			WithMinReadySeconds(5).
			WithProgressDeadlineSeconds(600).
			WithStrategy(appsv1ac.DeploymentStrategy().WithType(appsv1.RollingUpdateDeploymentStrategyType).
				WithRollingUpdate(appsv1ac.RollingUpdateDeployment().
					WithMaxSurge(intstr.FromString("25%")).
					WithMaxUnavailable(intstr.FromInt32(0)))).
			WithSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector())).
			WithTemplate(corev1ac.PodTemplateSpec().WithLabels(podLabels).WithAnnotations(release).
				WithSpec(pod.WithContainers(container))))
	return o
}

// containerSecurity is what the container may do: never gain privileges, and, for an image whose user isn't root,
// nothing a root process could, and, for one whose user is a number, run only as that user.
func containerSecurity(user string) *corev1ac.SecurityContextApplyConfiguration {
	sc := corev1ac.SecurityContext().WithAllowPrivilegeEscalation(false)
	if (images.Image{User: user}).Root() {
		return sc
	}
	sc.WithCapabilities(corev1ac.Capabilities().WithDrop("ALL"))
	// The kubelet can only check a user that's a number isn't root
	uid, _, _ := strings.Cut(user, ":")
	if _, err := strconv.ParseUint(uid, 10, 32); err == nil {
		sc.WithRunAsNonRoot(true)
	}
	return sc
}

// hashed is an immutable Secret of the data, named prefix and the first eight hex digits of a hash of its content, so
// new content is a new Secret and the replicas that read the old one keep it until they go.
func hashed(t target, prefix string, kind corev1.SecretType, data map[string][]byte) *corev1ac.SecretApplyConfiguration {
	h := sha256.New()
	for _, key := range slices.Sorted(maps.Keys(data)) {
		h.Write([]byte(key))
		h.Write([]byte{0})
		h.Write(data[key])
		h.Write([]byte{0})
	}
	name := prefix + "-" + hex.EncodeToString(h.Sum(nil))[:8]
	return corev1ac.Secret(name, t.namespace).WithLabels(t.labels()).WithImmutable(true).WithType(kind).WithData(data)
}

func variableData(vars map[string]string) map[string][]byte {
	data := make(map[string][]byte, len(vars))
	for k, v := range vars {
		data[k] = []byte(v)
	}
	return data
}

// dockerConfig is the login as a .dockerconfigjson for the image's registry, which the kubelet pulls it with.
func dockerConfig(image string, login images.Login) []byte {
	auth := base64.StdEncoding.EncodeToString([]byte(login.Username + ":" + login.Password))
	config, _ := json.Marshal(map[string]any{"auths": map[string]any{
		images.RegistryOf(image): map[string]string{"username": login.Username, "password": login.Password, "auth": auth},
	}})
	return config
}

// tagOf is the tag of a reference such as docker.io/library/nginx:1.29@sha256:…, empty when it has none.
func tagOf(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		return ref[colon+1:]
	}
	return ""
}

func mebibytes(n int) resource.Quantity {
	return *resource.NewQuantity(int64(n)<<20, resource.BinarySI)
}
