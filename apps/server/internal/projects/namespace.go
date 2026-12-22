package projects

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	rbacv1ac "k8s.io/client-go/applyconfigurations/rbac/v1"
	"sigs.k8s.io/yaml"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

var (
	//go:embed namespace.sh
	namespaceScript string
	//go:embed admit.sh
	admitScript string
	//go:embed delete.sh
	deleteScript string
)

const (
	// prepareTimeout bounds making a namespace ready: logging in, which gives up after 15 s, giving the deployer its
	// access and applying the namespace's objects, whose every kubectl request gives up after 10 s, and waiting up to
	// 10 s for its default ServiceAccount
	prepareTimeout = time.Minute
	// discardTimeout bounds starting to delete a namespace Velrod made for a project it then didn't keep
	discardTimeout = 30 * time.Second
	// deleteTimeout bounds deleting a namespace, which the script waits 10 minutes for
	deleteTimeout = 11 * time.Minute
)

// ErrNamespaceExists means the cluster has a namespace of the name asked for, which isn't the environment's.
var ErrNamespaceExists = errors.New("the cluster already has a namespace of this name")

// ClusterError says why Velrod couldn't change a cluster, in a sentence for the person to act on.
type ClusterError struct {
	Reason string
	// loggedIn is whether Velrod got as far as running its script, which may have changed something
	loggedIn bool
}

func (e *ClusterError) Error() string { return e.Reason }

// Namespaces makes environments' namespaces ready on their clusters, and deletes them, as root on the clusters'
// control planes.
type Namespaces struct {
	logIn func(ctx context.Context, cl clusters.Cluster) (*remote.RootLogin, error)
}

// NewNamespaces returns Namespaces that log in to control planes as cp does.
func NewNamespaces(cp *kube.ControlPlanes) *Namespaces {
	return &Namespaces{logIn: cp.LogIn}
}

// Prepare makes the environment's namespace ready for services, once Velrod's deployer has its access in the cluster:
// the namespace, with what any container made in it without them gets, its isolation from other namespaces, and the
// deployer let in. It applies them again to a namespace Velrod made for the environment. It returns ErrNamespaceExists
// when the cluster has another namespace of that name, and a *ClusterError when Velrod couldn't log in or the cluster
// refused.
func (n *Namespaces) Prepare(ctx context.Context, cl clusters.Cluster, p Project, env Environment) error {
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	site, err := n.Open(ctx, cl)
	if err != nil {
		return err
	}
	defer site.Close()
	return site.Prepare(ctx, p, env)
}

// Site is a login to a cluster's control plane, to make a namespace there with nothing more from Velrod's database.
type Site interface {
	Prepare(ctx context.Context, p Project, env Environment) error
	Close() error
}

type site struct {
	*remote.RootLogin
	cluster clusters.Cluster
}

// Open logs in to the cluster's control plane, returning a *ClusterError when it couldn't.
func (n *Namespaces) Open(ctx context.Context, cl clusters.Cluster) (Site, error) {
	s, err := n.open(ctx, cl)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (n *Namespaces) open(ctx context.Context, cl clusters.Cluster) (*site, error) {
	login, err := n.logIn(ctx, cl)
	if loginErr, ok := errors.AsType[*kube.LoginError](err); ok {
		return nil, &ClusterError{Reason: loginErr.Reason}
	}
	if err != nil {
		return nil, err
	}
	return &site{login, cl}, nil
}

// Prepare is Namespaces' through the login.
func (s *site) Prepare(ctx context.Context, p Project, env Environment) error {
	manifest, err := namespaceManifest(p, env)
	if err != nil {
		return err
	}
	out, err := s.run(ctx, env, kube.Deployer.Ensure()+namespaceScript, manifest,
		"Velrod couldn't make the namespace "+env.Namespace)
	if err != nil {
		return err
	}
	said := remote.Sections(out)
	if _, taken := said["taken"]; taken {
		return ErrNamespaceExists
	}
	if _, ready := said["ready"]; !ready {
		return &ClusterError{Reason: fmt.Sprintf("Velrod couldn't tell whether it made the namespace %s on %s.", env.Namespace, s.cluster.Name), loggedIn: true}
	}
	return nil
}

// Admit lets Velrod's deployer back into the environment's namespace, to delete what's in it, as someone may have cut it
// off. Unlike Prepare, it never makes the namespace, which may be being deleted: it reports whether the cluster has it. It
// returns a *ClusterError when Velrod couldn't log in or the cluster refused.
func (n *Namespaces) Admit(ctx context.Context, cl clusters.Cluster, p Project, env Environment) (there bool, err error) {
	binding, err := manifest(deployerBinding(p, env))
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	s, err := n.open(ctx, cl)
	if err != nil {
		return false, err
	}
	defer s.Close()
	out, err := s.run(ctx, env, kube.Deployer.Ensure()+admitScript, binding, "Velrod couldn't get into the namespace "+env.Namespace)
	if err != nil {
		return false, err
	}
	_, there = remote.Sections(out)["ready"]
	return there, nil
}

// Delete deletes the environment's namespace, with everything in it, and waits until it's gone. A namespace of that
// name that isn't the environment's stays. It returns a *ClusterError when Velrod couldn't log in or the cluster
// refused.
func (n *Namespaces) Delete(ctx context.Context, cl clusters.Cluster, env Environment) error {
	return n.delete(ctx, deleteTimeout, cl, env, "yes")
}

// Discard starts deleting the environment's namespace, if Velrod made one, without waiting for it to go: for a project
// whose making failed part way, so trying again isn't refused for the namespace it left.
func (n *Namespaces) Discard(ctx context.Context, cl clusters.Cluster, env Environment) error {
	return n.delete(ctx, discardTimeout, cl, env, "no")
}

// delete runs the script that deletes the environment's namespace, waiting for it to go when wait is yes.
func (n *Namespaces) delete(ctx context.Context, timeout time.Duration, cl clusters.Cluster, env Environment, wait string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s, err := n.open(ctx, cl)
	if err != nil {
		return err
	}
	defer s.Close()
	_, err = s.run(ctx, env, "wait="+wait+"\n"+deleteScript, "", "Velrod couldn't delete the namespace "+env.Namespace)
	return err
}

// run runs script about the environment's namespace as root on the control plane, with stdin as its input, and returns
// what it printed, or a *ClusterError starting with failed and the cluster's name when it couldn't.
func (s *site) run(ctx context.Context, env Environment, script, stdin, failed string) (string, error) {
	script = kube.Prelude + "namespace=" + remote.Quote(env.Namespace) + "\nenvironment=" + env.ID.String() + "\n" + script
	out, err := s.AsRoot(ctx, script, strings.NewReader(stdin))
	if err != nil || out.ExitCode != 0 {
		return "", &ClusterError{Reason: failed + " on " + s.cluster.Name + ": " + prose.EndSentence(remote.Err(err, out).Error()), loggedIn: true}
	}
	return string(out.Stdout), nil
}

// labels are what every object Velrod makes for an environment carries.
func labels(p Project, env Environment) map[string]string {
	return map[string]string{
		"app.kubernetes.io/managed-by": "velrod",
		"velrod.dev/project":           p.ID.String(),
		"velrod.dev/environment":       env.ID.String(),
	}
}

// namespaceManifest is the environment's namespace and what Velrod makes in it, as one manifest:
//   - the namespace, where Pod Security enforces the baseline profile, and warns of and audits what the restricted one
//     would refuse
//   - the requests any container made without them gets, and its memory limit
//   - a network policy that lets in only the environment's own Pods, where the cluster's network add-on enforces it
//   - the deployer's binding to velrod:apps, which is all it may change, and only here
func namespaceManifest(p Project, env Environment) (string, error) {
	l, ns := labels(p, env), env.Namespace
	return manifest(
		corev1ac.Namespace(ns).WithLabels(l).WithLabels(map[string]string{
			"pod-security.kubernetes.io/enforce": "baseline",
			"pod-security.kubernetes.io/warn":    "restricted",
			"pod-security.kubernetes.io/audit":   "restricted",
		}),
		corev1ac.LimitRange("velrod-defaults", ns).WithLabels(l).WithSpec(corev1ac.LimitRangeSpec().WithLimits(
			corev1ac.LimitRangeItem().WithType(corev1.LimitTypeContainer).
				WithDefaultRequest(corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")}).
				WithDefault(corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")}))),
		networkingv1ac.NetworkPolicy("velrod-isolation", ns).WithLabels(l).WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector()).
			WithPolicyTypes(networkingv1.PolicyTypeIngress).
			WithIngress(networkingv1ac.NetworkPolicyIngressRule().WithFrom(networkingv1ac.NetworkPolicyPeer().WithPodSelector(metav1ac.LabelSelector())))),
		deployerBinding(p, env),
	)
}

// deployerBinding lets Velrod's deployer into the environment's namespace.
func deployerBinding(p Project, env Environment) *rbacv1ac.RoleBindingApplyConfiguration {
	return rbacv1ac.RoleBinding("velrod-deployer", env.Namespace).WithLabels(labels(p, env)).
		WithRoleRef(rbacv1ac.RoleRef().WithAPIGroup("rbac.authorization.k8s.io").WithKind("ClusterRole").WithName("velrod:apps")).
		WithSubjects(rbacv1ac.Subject().WithKind("ServiceAccount").WithName(kube.Deployer.Name).WithNamespace("kube-system"))
}

// manifest is the objects as one, for kubectl apply.
func manifest(objects ...any) (string, error) {
	docs := make([]string, len(objects))
	for i, o := range objects {
		doc, err := yaml.Marshal(o)
		if err != nil {
			return "", err
		}
		docs[i] = string(doc)
	}
	return strings.Join(docs, "---\n"), nil
}
