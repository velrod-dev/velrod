package services

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	batchv1ac "k8s.io/client-go/applyconfigurations/batch/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	policyv1ac "k8s.io/client-go/applyconfigurations/policy/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/certificates"
	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/templates"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// The labels and annotations Velrod reads back
const (
	serviceLabel = "velrod.dev/service"
	// preDeployLabel is the service a pre-deploy command's Pod runs for
	preDeployLabel    = "velrod.dev/pre-deploy-of"
	releaseAnnotation = "velrod.dev/release"
)

// target is where a release runs, and what its cluster can do.
type target struct {
	cluster, project, environment, service uuid.UUID
	namespace, hostname                    string
	// userNamespaces is whether every node can run Pods in user namespaces of their own
	userNamespaces bool
	// archs are the architectures the Pods may run on, when the image isn't built for every node's; nil means any
	archs []string
	// avoids are the hostname labels of the Nodes that will never have what its Pods need
	avoids []string
	// volumes are the service's, by ID, whichever of them a release mounts
	volumes map[uuid.UUID]volumes.Volume
	// certificate is the service's, nil until it has one
	certificate *certificates.Certificate
}

// holder is the one node that can run a release with the settings, as what it mounts is on its disk, empty when any may.
func (t target) holder(s Settings) string {
	for _, id := range s.Mounts.IDs() {
		if on := t.volumes[id].NodeName; on != "" {
			return on
		}
	}
	return ""
}

// led is the service as its domains know it.
func (t target) led() domains.Service {
	return domains.Service{Cluster: t.cluster, Environment: t.environment, ID: t.service}
}

// targetOf is where the service runs, before anything's read of its cluster.
func targetOf(svc Service) target {
	t := target{cluster: svc.Environment.ClusterID, project: svc.ProjectID, environment: svc.Environment.ID, service: svc.ID, namespace: svc.Environment.Namespace,
		hostname: svc.Hostname, volumes: map[uuid.UUID]volumes.Volume{}}
	for _, v := range svc.Volumes {
		t.volumes[v.ID] = v
	}
	return t
}

// spec is what a release renders from: its number and settings, its image pinned to its digest with the user it runs
// as, and its variables and login.
type spec struct {
	number   int
	settings Settings
	// stopped is whether none of its replicas run, whatever its settings say, as when its service was stopped
	stopped   bool
	image     string
	user      string
	variables map[string]string
	login     *images.Login
	// back is whether it's the live release put back, after another failed or the cluster lost it
	back bool
}

// objects are what a release renders as, in the order they're applied: what the Pods read, how they're reached, the
// workload that runs them, and the budget that keeps them up through drains.
type objects struct {
	secrets  []*corev1ac.SecretApplyConfiguration
	services []*corev1ac.ServiceApplyConfiguration
	policies []*networkingv1ac.NetworkPolicyApplyConfiguration
	// runsAs is the workload's kind
	runsAs   workloadKind
	workload workloadObject
	budgets  []*policyv1ac.PodDisruptionBudgetApplyConfiguration
	// job runs the pre-deploy command, after the Secrets and before the rest; nil without one
	job *batchv1ac.JobApplyConfiguration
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
// by its content, so a change of them rolls out like any other. One with volumes runs as a StatefulSet instead, whose one
// replica stops before the next starts.
func render(t target, r spec) objects {
	s := r.settings
	o := objects{runsAs: s.runsAs()}
	runs := s.runtime()
	if runs.User != 0 {
		r.user = strconv.FormatInt(runs.User, 10)
	}
	var env, pull string
	if vars := environment(runs, r.variables); len(vars) > 0 {
		secret := hashed(t, t.hostname+"-env", corev1.SecretTypeOpaque, textData(vars))
		o.secrets = append(o.secrets, secret)
		env = *secret.Name
	}
	if r.login != nil {
		secret := hashed(t, t.hostname+"-pull", corev1.SecretTypeDockerConfigJson,
			map[string][]byte{corev1.DockerConfigJsonKey: dockerConfig(r.image, *r.login)})
		o.secrets = append(o.secrets, secret)
		pull = *secret.Name
	}
	pod, container := podFor(t, r, t.hostname, env, pull)
	mount(t, r, pod, container)
	o.secrets = append(o.secrets, equip(t, runs, pod, container)...)
	// In place of the image's command, but after its entrypoint, which may set things up first, or give up root. What's
	// invalid was never saved
	args, _ := startArgs(s.Start)
	container.WithArgs(args...)
	if s.PreDeploy != "" {
		o.job = preDeployJob(t, r, env, pull)
	}

	o.services, o.policies = reach(t, s.Ports)
	if len(s.Ports) > 0 {
		for _, p := range s.Ports {
			container.WithPorts(corev1ac.ContainerPort().WithName(portName(p)).WithContainerPort(int32(p.Number)).WithProtocol(corev1.ProtocolTCP))
		}

		// Checks on the first port: of its HTTP path when it has one, else that it takes connections. Startup has a few
		// minutes to pass, then readiness gates traffic; nothing restarts a replica that fails one
		first := intstr.FromInt32(int32(s.Ports[0].Number))
		check := func() *corev1ac.ProbeApplyConfiguration {
			if s.Health != "" {
				return corev1ac.Probe().WithHTTPGet(corev1ac.HTTPGetAction().WithPath(s.Health).WithPort(first))
			}
			return corev1ac.Probe().WithTCPSocket(corev1ac.TCPSocketAction().WithPort(first))
		}
		start, _ := o.runsAs.patience()
		container.
			WithStartupProbe(check().WithPeriodSeconds(5).WithTimeoutSeconds(3).WithFailureThreshold(int32(start / (5 * time.Second)))).
			WithReadinessProbe(check().WithPeriodSeconds(5).WithTimeoutSeconds(3).WithFailureThreshold(3))
		if o.runsAs.overlaps() {
			// Endpoints stop sending it traffic before it's told to stop. Where nothing else could take it, a pause would only
			// keep the next replica waiting
			container.WithLifecycle(corev1ac.Lifecycle().WithPreStop(corev1ac.LifecycleHandler().WithSleep(corev1ac.SleepAction().WithSeconds(5))))
		}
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
	replicas := s.Replicas
	if r.stopped {
		replicas = 0
	}
	release := map[string]string{releaseAnnotation: strconv.Itoa(r.number)}
	podLabels := t.labels()
	if tag := tagOf(r.image); tag != "" && len(validation.IsValidLabelValue(tag)) == 0 {
		podLabels["app.kubernetes.io/version"] = tag
	}
	o.workload = o.runsAs.render(t, replicas,
		corev1ac.PodTemplateSpec().WithLabels(podLabels).WithAnnotations(release).WithSpec(pod.WithContainers(container)))
	return o
}

// sharedGroup owns volumes an image that doesn't run as root writes to, as its processes are in it too. It's of no meaning on
// the node
const sharedGroup = 1000

// mount mounts the release's volumes in its replica, which gets longer to stop, as one with data may have much to write.
func mount(t target, r spec, pod *corev1ac.PodSpecApplyConfiguration, container *corev1ac.ContainerApplyConfiguration) {
	if len(r.settings.Mounts) == 0 {
		return
	}
	pod.WithTerminationGracePeriodSeconds(120)
	if !(images.Image{User: r.user}).Root() {
		pod.SecurityContext.WithFSGroup(sharedGroup).WithFSGroupChangePolicy(corev1.FSGroupChangeOnRootMismatch)
	}
	for i, m := range r.settings.Mounts {
		name := "volume-" + strconv.Itoa(i+1)
		pod.WithVolumes(corev1ac.Volume().WithName(name).
			WithPersistentVolumeClaim(corev1ac.PersistentVolumeClaimVolumeSource().WithClaimName(t.volumes[m.Volume].Claim)))
		at := corev1ac.VolumeMount().WithName(name).WithMountPath(m.Path)
		if folder := r.settings.runtime().Folder; folder != "" {
			at.WithSubPath(folder)
		}
		container.WithVolumeMounts(at)
	}
}

// environment is what the container of a service gets of its variables, which its template may have it get by other names.
func environment(runs templates.Runtime, variables map[string]string) map[string]string {
	if len(runs.Environment) == 0 {
		return variables
	}
	out := make(map[string]string, len(runs.Environment))
	for name, from := range runs.Environment {
		out[name] = variables[from]
	}
	return out
}

// equip gives the replica of a service made from a template what that says it runs with: its user, its shared memory, which
// counts as memory it uses, and its certificate and files, in the Secrets it returns, which only root and the group its image
// runs as can read.
func equip(t target, runs templates.Runtime, pod *corev1ac.PodSpecApplyConfiguration, container *corev1ac.ContainerApplyConfiguration) (secrets []*corev1ac.SecretApplyConfiguration) {
	if runs.User != 0 {
		container.SecurityContext.WithRunAsUser(runs.User).WithRunAsGroup(runs.User)
	}
	if runs.ReadOnly {
		container.SecurityContext.WithReadOnlyRootFilesystem(true)
	}
	if runs.Group != 0 {
		pod.SecurityContext.WithFSGroup(runs.Group).WithFSGroupChangePolicy(corev1.FSGroupChangeOnRootMismatch)
	}
	if runs.SharedMemory > 0 {
		pod.WithVolumes(corev1ac.Volume().WithName("shared-memory").
			WithEmptyDir(corev1ac.EmptyDirVolumeSource().WithMedium(corev1.StorageMediumMemory).WithSizeLimit(mebibytes(runs.SharedMemory))))
		container.WithVolumeMounts(corev1ac.VolumeMount().WithName("shared-memory").WithMountPath("/dev/shm"))
	}
	attach := func(volume, suffix string, data map[string][]byte) {
		secret := hashed(t, t.hostname+suffix, corev1.SecretTypeOpaque, data)
		secrets = append(secrets, secret)
		pod.WithVolumes(corev1ac.Volume().WithName(volume).
			WithSecret(corev1ac.SecretVolumeSource().WithSecretName(*secret.Name).WithDefaultMode(0o440)))
	}
	if c := t.certificate; runs.Certificate && c != nil {
		attach("certificate", "-tls", map[string][]byte{
			"ca.crt": c.Authority, "tls.crt": c.Certificate, "tls.key": c.Key, "tls.pem": slices.Concat(c.Certificate, c.Key),
		})
		container.WithVolumeMounts(corev1ac.VolumeMount().WithName("certificate").WithMountPath(templates.CertificateFolder).WithReadOnly(true))
	}
	if len(runs.Files) > 0 {
		files := make(map[string]string, len(runs.Files))
		for _, at := range slices.Sorted(maps.Keys(runs.Files)) {
			files[path.Base(at)] = runs.Files[at]
			container.WithVolumeMounts(corev1ac.VolumeMount().WithName("files").WithMountPath(at).WithSubPath(path.Base(at)).WithReadOnly(true))
		}
		attach("files", "-files", textData(files))
	}
	return secrets
}

// reach is how the ports are reached: a Service for the project's own Pods, and for those open on every node, another
// with a NetworkPolicy letting anyone in. Each port leads to the replicas' port of its name, so only to replicas that
// have it, whichever releases they run.
func reach(t target, ports []Port) (services []*corev1ac.ServiceApplyConfiguration, policies []*networkingv1ac.NetworkPolicyApplyConfiguration) {
	service := func(name string, kind corev1.ServiceType, ports []Port) *corev1ac.ServiceApplyConfiguration {
		spec := corev1ac.ServiceSpec().WithType(kind).WithSelector(t.selector())
		for _, p := range ports {
			spec.WithPorts(corev1ac.ServicePort().WithName(portName(p)).WithPort(int32(p.Number)).
				WithTargetPort(intstr.FromString(portName(p))).WithProtocol(corev1.ProtocolTCP))
		}
		return corev1ac.Service(name, t.namespace).WithLabels(t.labels()).WithSpec(spec)
	}
	if len(ports) == 0 {
		return nil, nil
	}
	services = append(services, service(t.hostname, corev1.ServiceTypeClusterIP, ports))
	var onNodes []Port
	open := networkingv1ac.NetworkPolicySpec().WithPodSelector(metav1ac.LabelSelector().WithMatchLabels(t.selector())).
		WithPolicyTypes(networkingv1.PolicyTypeIngress)
	for _, p := range ports {
		if p.OnNodes {
			onNodes = append(onNodes, p)
			// From anywhere: the namespace's own policy lets in only its Pods
			open.WithIngress(networkingv1ac.NetworkPolicyIngressRule().
				WithPorts(networkingv1ac.NetworkPolicyPort().WithProtocol(corev1.ProtocolTCP).WithPort(intstr.FromInt32(int32(p.Number)))))
		}
	}
	if len(onNodes) > 0 {
		name := t.hostname + nodesSuffix
		services = append(services, service(name, corev1.ServiceTypeNodePort, onNodes))
		policies = append(policies, networkingv1ac.NetworkPolicy(name, t.namespace).WithLabels(t.labels()).WithSpec(open))
	}
	return services, policies
}

// mainPort is the first of the ports, which domains lead to unless they name another, 0 with none.
func mainPort(ports []Port) int {
	if len(ports) == 0 {
		return 0
	}
	return ports[0].Number
}

func portName(p Port) string { return "port-" + strconv.Itoa(p.Number) }

// portsDuring are the ports open while a release with the ports next takes the place of one with was: both's, as the
// replicas of the one before answer at theirs until the last of them goes.
func portsDuring(next, was []Port) []Port {
	ports := slices.Clone(next)
	for _, p := range was {
		if i := slices.IndexFunc(ports, func(q Port) bool { return q.Number == p.Number }); i >= 0 {
			ports[i].OnNodes = ports[i].OnNodes || p.OnNodes
		} else {
			ports = append(ports, p)
		}
	}
	return ports
}

// podFor is a Pod running the release's image as a container named name, as every Pod of the service runs: in a user
// namespace of its own with seccomp, no API token and no variables of other Services, sized as its settings say, on a
// node of an architecture its image is built for and that has what it needs, with its variables from the Secret env and its image pulled with
// the Secret pull, each when named.
func podFor(t target, r spec, name, env, pull string) (*corev1ac.PodSpecApplyConfiguration, *corev1ac.ContainerApplyConfiguration) {
	s := r.settings
	pod := corev1ac.PodSpec().
		WithAutomountServiceAccountToken(false).
		WithEnableServiceLinks(false).
		WithTerminationGracePeriodSeconds(30).
		WithSecurityContext(corev1ac.PodSecurityContext().WithSeccompProfile(corev1ac.SeccompProfile().WithType(corev1.SeccompProfileTypeRuntimeDefault)))
	if t.userNamespaces {
		pod.WithHostUsers(false)
	}
	container := corev1ac.Container().WithName(name).WithImage(r.image).
		WithResources(corev1ac.ResourceRequirements().
			WithRequests(corev1.ResourceList{
				corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(s.CPU), resource.DecimalSI),
				corev1.ResourceMemory: mebibytes(s.Memory),
			}).
			WithLimits(corev1.ResourceList{corev1.ResourceMemory: mebibytes(s.Memory)})).
		WithSecurityContext(containerSecurity(r.user))
	if env != "" {
		container.WithEnvFrom(corev1ac.EnvFromSource().WithSecretRef(corev1ac.SecretEnvSource().WithName(env)))
	}
	if pull != "" {
		pod.WithImagePullSecrets(corev1ac.LocalObjectReference().WithName(pull))
	}
	if t.archs != nil || t.avoids != nil {
		// Every one of these has to hold
		on := corev1ac.NodeSelectorTerm()
		if t.archs != nil {
			on.WithMatchExpressions(corev1ac.NodeSelectorRequirement().WithKey(corev1.LabelArchStable).WithOperator(corev1.NodeSelectorOpIn).WithValues(t.archs...))
		}
		if t.avoids != nil {
			on.WithMatchExpressions(corev1ac.NodeSelectorRequirement().WithKey(corev1.LabelHostname).WithOperator(corev1.NodeSelectorOpNotIn).WithValues(t.avoids...))
		}
		pod.WithAffinity(corev1ac.Affinity().WithNodeAffinity(corev1ac.NodeAffinity().
			WithRequiredDuringSchedulingIgnoredDuringExecution(corev1ac.NodeSelector().WithNodeSelectorTerms(on))))
	}
	return pod, container
}

// preDeployJob is the Job that runs the release's pre-deploy command once, with /bin/sh, in a Pod like its replicas'
// but for ports and checks. It never retries, stops after preDeployTimeout, and goes an hour after it ends, its output
// in the release's log by then.
func preDeployJob(t target, r spec, env, pull string) *batchv1ac.JobApplyConfiguration {
	pod, container := podFor(t, r, "pre-deploy", env, pull)
	// Kubernetes puts a variable in place of each $(NAME) before the shell sees it, unless its $ is doubled
	container.WithCommand("/bin/sh", "-c", strings.ReplaceAll(r.settings.PreDeploy, "$", "$$"))
	labels := t.labels()
	labels["app.kubernetes.io/component"] = "pre-deploy"
	// Its Pod has a label of its own in place of the service's, which picks the replicas its Services send traffic to
	podLabels := maps.Clone(labels)
	delete(podLabels, serviceLabel)
	podLabels[preDeployLabel] = t.service.String()
	return batchv1ac.Job(preDeployName(t, r.number), t.namespace).WithLabels(labels).
		WithSpec(batchv1ac.JobSpec().
			WithBackoffLimit(0).
			WithActiveDeadlineSeconds(int64(preDeployTimeout / time.Second)).
			WithTTLSecondsAfterFinished(int32(time.Hour / time.Second)).
			WithTemplate(corev1ac.PodTemplateSpec().WithLabels(podLabels).
				// The Job's own limit takes the cluster to stop it, and this one, a little after it, only its node
				WithSpec(pod.WithActiveDeadlineSeconds(int64((preDeployTimeout + 30*time.Second) / time.Second)).WithRestartPolicy(corev1.RestartPolicyNever).WithContainers(container))))
}

// preDeployName is the release's pre-deploy Job's name: the hostname and the release's number. A Job's name is a label
// value of its Pods, so 63 characters at most: a hostname that doesn't fit is cut, and ends in the service's ID's last
// digits, so services whose names start the same don't share a Job.
func preDeployName(t target, number int) string {
	name, suffix := t.hostname, "-v"+strconv.Itoa(number)+"-pre-deploy"
	if room := validation.LabelValueMaxLength - len(suffix); len(name) > room {
		id := t.service.String()
		id = "-" + id[len(id)-8:]
		name = strings.TrimRight(name[:room-len(id)], "-") + id
	}
	return name + suffix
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

func textData(vars map[string]string) map[string][]byte {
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
