package services

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// applyOptions apply as Velrod's field manager, whose settings win over any made since.
var applyOptions = metav1.ApplyOptions{FieldManager: "velrod", Force: true}

// applySecrets applies the release's Secrets, which its pre-deploy command and its replicas read, and returns what it
// applied, by kind and name.
func applySecrets(ctx context.Context, c kubernetes.Interface, o objects) (applied []string, err error) {
	for _, s := range o.secrets {
		if _, err := c.CoreV1().Secrets(*s.Namespace).Apply(ctx, s, applyOptions); err != nil {
			return nil, err
		}
		applied = append(applied, "Secret "+*s.Name)
	}
	return applied, nil
}

// applyReach applies what reaches the release, and returns the ports on every node Kubernetes assigned the service's
// ports, and what it applied, by kind and name.
func applyReach(ctx context.Context, c kubernetes.Interface, o objects) (nodePorts map[int]int, applied []string, err error) {
	nodePorts = map[int]int{}
	for _, s := range o.services {
		res, err := c.CoreV1().Services(*s.Namespace).Apply(ctx, s, applyOptions)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range res.Spec.Ports {
			if p.NodePort != 0 {
				nodePorts[int(p.Port)] = int(p.NodePort)
			}
		}
		applied = append(applied, "Service "+*s.Name)
	}
	for _, p := range o.policies {
		if _, err := c.NetworkingV1().NetworkPolicies(*p.Namespace).Apply(ctx, p, applyOptions); err != nil {
			return nil, nil, err
		}
		applied = append(applied, "NetworkPolicy "+*p.Name)
	}
	return nodePorts, applied, nil
}

// apply applies what the release's replicas read, what reaches them and what runs them, in order, and returns the ports on
// every node Kubernetes assigned the service's ports, and the Deployment, its status still of the release before.
func apply(ctx context.Context, c kubernetes.Interface, o objects, log logf) (map[int]int, *appsv1.Deployment, error) {
	applied, err := applySecrets(ctx, c, o)
	if err != nil {
		return nil, nil, err
	}
	nodePorts, reached, err := applyReach(ctx, c, o)
	if err != nil {
		return nil, nil, err
	}
	d, err := c.AppsV1().Deployments(*o.deployment.Namespace).Apply(ctx, o.deployment, applyOptions)
	if err != nil {
		return nil, nil, err
	}
	applied = append(append(applied, reached...), "Deployment "+*o.deployment.Name)
	for _, b := range o.budgets {
		if _, err := c.PolicyV1().PodDisruptionBudgets(*b.Namespace).Apply(ctx, b, applyOptions); err != nil {
			return nil, nil, err
		}
		applied = append(applied, "PodDisruptionBudget "+*b.Name)
	}
	log(runlog.Info, "Applied %s.", prose.JoinAnd(applied))
	return nodePorts, d, nil
}

// prune deletes the service's objects these objects don't name, as a port's or the variables' that a release before
// had. Its Deployment is the same one throughout, and a finished pre-deploy command's Job goes on its own an hour
// after, so Logs keeps its output that long. Unless the Deployment is these objects', it still reads the Secrets of
// another release, which stay.
func prune(ctx context.Context, c kubernetes.Interface, t target, o objects, applied bool) error {
	keep := map[string]bool{}
	for _, s := range o.secrets {
		keep["Secret/"+*s.Name] = true
	}
	for _, s := range o.services {
		keep["Service/"+*s.Name] = true
	}
	for _, p := range o.policies {
		keep["NetworkPolicy/"+*p.Name] = true
	}
	for _, b := range o.budgets {
		keep["PodDisruptionBudget/"+*b.Name] = true
	}
	return deleteObjects(ctx, c, t, func(kind, name string) bool {
		return kind != "Deployment" && kind != "Job" && (applied || kind != "Secret") && !keep[kind+"/"+name]
	})
}

// deleteAll deletes every object Velrod made for the service, its Deployment first, so its replicas stop.
func deleteAll(ctx context.Context, c kubernetes.Interface, t target) error {
	return deleteObjects(ctx, c, t, func(string, string) bool { return true })
}

// deleteObjects deletes the service's objects that drop says to, of each kind Velrod makes for it, with the Pods of
// those that have any.
func deleteObjects(ctx context.Context, c kubernetes.Interface, t target, drop func(kind, name string) bool) error {
	deployments, jobs := c.AppsV1().Deployments(t.namespace), c.BatchV1().Jobs(t.namespace)
	secrets, services := c.CoreV1().Secrets(t.namespace), c.CoreV1().Services(t.namespace)
	policies, budgets := c.NetworkingV1().NetworkPolicies(t.namespace), c.PolicyV1().PodDisruptionBudgets(t.namespace)
	kinds := []struct {
		kind   string
		list   func(context.Context, metav1.ListOptions) (runtime.Object, error)
		delete func(context.Context, string, metav1.DeleteOptions) error
	}{
		{"Deployment", listed(deployments.List), deployments.Delete},
		{"Job", listed(jobs.List), jobs.Delete},
		{"Secret", listed(secrets.List), secrets.Delete},
		{"Service", listed(services.List), services.Delete},
		{"NetworkPolicy", listed(policies.List), policies.Delete},
		{"PodDisruptionBudget", listed(budgets.List), budgets.Delete},
	}
	background := metav1.DeletePropagationBackground
	for _, k := range kinds {
		found, err := k.list(ctx, metav1.ListOptions{LabelSelector: serviceLabel + "=" + t.service.String()})
		if err != nil {
			return err
		}
		if err := meta.EachListItem(found, func(o runtime.Object) error {
			named, err := meta.Accessor(o)
			if err != nil || !drop(k.kind, named.GetName()) {
				return err
			}
			err = k.delete(ctx, named.GetName(), metav1.DeleteOptions{PropagationPolicy: &background})
			if k8serrors.IsNotFound(err) {
				return nil
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// listed is a typed client's List, returning what it lists as any kind's.
func listed[L runtime.Object](list func(context.Context, metav1.ListOptions) (L, error)) func(context.Context, metav1.ListOptions) (runtime.Object, error) {
	return func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) { return list(ctx, o) }
}
