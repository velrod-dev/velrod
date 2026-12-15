package connect

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/observer"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

const (
	// loginTimeout bounds logging in to a cluster's other nodes, all at once, and reading which server each is
	loginTimeout = 30 * time.Second
	// grantTimeout bounds giving Velrod's read-only account its access, whose kubectl gives up after 10 s
	grantTimeout = 15 * time.Second
)

// NotConnectedError says why Velrod didn't connect a cluster it read, in sentences for the person to act on: what keeps
// Velrod from managing it, how its Nodes differ from the ones named, or why logins to them failed.
type NotConnectedError struct {
	Reason string
	// Nodes are the nodes named that Velrod couldn't connect, in the order given
	Nodes []NodeProblem
}

// NodeProblem says why Velrod couldn't connect the node at Index among those given.
type NodeProblem struct {
	Index        int
	Name, Reason string
}

// Error is the reason, then why for each node.
func (e *NotConnectedError) Error() string {
	parts := []string{e.Reason}
	for _, n := range e.Nodes {
		parts = append(parts, n.Name+": "+n.Reason)
	}
	return strings.Join(parts, " ")
}

// Connect reads the cluster again from the control plane among n's nodes, then logs in to each of its other nodes as
// root, and checks each login reaches the server that runs its Node. Once all of it has, it gives Velrod's read-only
// account its access in the cluster, which Velrod reads the nodes' usage as, and which is all it changes there. It
// returns n as clusters.Store's Create keeps it: with the cluster's settings, and each node connected, with its
// InternalIP and the host key its server presented. n gives the cluster's name and a login for each of its Nodes, by
// name and role.
//
// It returns a *validation.Error naming each invalid login, an *UnreadError when it couldn't read the cluster, a
// *NotConnectedError when the cluster or a login is why it won't connect it, and another error when Velrod's own key
// couldn't be read.
func (c *Connector) Connect(ctx context.Context, n clusters.New) (clusters.New, error) {
	list, err := clusters.CheckNodes(n.Nodes)
	if err != nil {
		return clusters.New{}, err
	}
	signer, err := c.signer(ctx)
	if err != nil {
		return clusters.New{}, err
	}
	cp := slices.IndexFunc(list, func(node nodes.New) bool { return node.Role == nodes.RoleControlPlane })
	f, l, err := c.read(ctx, signer, target(list[cp]))
	if err != nil {
		return clusters.New{}, err
	}
	defer l.Close()
	if len(f.Problems) > 0 {
		return clusters.New{}, &NotConnectedError{Reason: strings.Join(f.Problems, " ")}
	}
	named, err := match(f, list)
	if err != nil {
		return clusters.New{}, err
	}
	list[cp].HostKey = l.hostKey
	if err := c.logInToOthers(ctx, signer, list, named, f.Nodes); err != nil {
		return clusters.New{}, err
	}
	if err := giveObserver(ctx, l); err != nil {
		return clusters.New{}, err
	}
	for i := range list {
		list[i].InternalIP, list[i].Connected = named[i].InternalIP, true
	}
	return clusters.New{
		Name: n.Name, KubernetesVersion: f.KubernetesVersion, ContainerRuntime: f.ContainerRuntime, CNI: f.CNI,
		PodNetworkCIDR: f.PodNetworkCIDR, ServiceCIDR: f.ServiceCIDR, DNSDomain: f.DNSDomain,
		ControlPlaneEndpoint: f.ControlPlaneEndpoint, ScheduleOnControlPlane: f.ScheduleOnControlPlane, Nodes: list,
	}, nil
}

// giveObserver gives Velrod's read-only account its access in the cluster, through the control plane's login, l.
func giveObserver(ctx context.Context, l *login) error {
	ctx, cancel := context.WithTimeout(ctx, grantTimeout)
	defer cancel()
	out, err := l.asRoot(ctx, observerScript)
	if err != nil || out.ExitCode != 0 {
		return &NotConnectedError{Reason: fmt.Sprintf("Velrod couldn't give its read-only account, %s, which reads the nodes' usage, access to the cluster: %s",
			observer.Name, prose.EndSentence(failure(err, out)))}
	}
	return nil
}

// observerScript applies the account's manifest as root, with kubectl on the control plane
var observerScript = "kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s " + observer.Apply +
	" <<'VELROD'\n" + observer.Manifest + "VELROD\n"

// match finds the Node each login names, in the order given, or says how the cluster's Nodes differ from the ones
// named, as when a Node joined or left since the cluster was read.
func match(f Found, list []nodes.New) ([]FoundNode, error) {
	unnamed := make(map[string]FoundNode, len(f.Nodes))
	for _, fn := range f.Nodes {
		unnamed[fn.Name] = fn
	}
	named := make([]FoundNode, len(list))
	var problems []NodeProblem
	for i, n := range list {
		fn, ok := unnamed[n.Name]
		delete(unnamed, n.Name)
		named[i] = fn
		switch {
		case !ok:
			problems = append(problems, NodeProblem{i, n.Name, fmt.Sprintf("The cluster has no Node named %s.", n.Name)})
		case n.Role != fn.Role && fn.Role == nodes.RoleControlPlane:
			problems = append(problems, NodeProblem{i, n.Name, fmt.Sprintf("%s is the cluster's control plane, not a worker.", n.Name)})
		case n.Role != fn.Role:
			problems = append(problems, NodeProblem{i, n.Name, fmt.Sprintf("%s is a worker, not the cluster's control plane.", n.Name)})
		}
	}
	if len(unnamed) == 0 && len(problems) == 0 {
		return named, nil
	}
	reason := "The cluster's Nodes aren't the ones named here."
	if missing := slices.Sorted(maps.Keys(unnamed)); len(missing) == 1 {
		reason = fmt.Sprintf("There's no login here for the cluster's Node %s.", missing[0])
	} else if len(missing) > 1 {
		reason = fmt.Sprintf("There's no login here for the cluster's Nodes %s.", prose.JoinAnd(missing))
	}
	return nil, &NotConnectedError{Reason: reason + " Read the cluster again, and give a login for each of its Nodes.", Nodes: problems}
}

// logInToOthers logs in to every node but the control plane, all at once, and checks each login reaches the server
// that runs its Node, keeping the host key each server presented. all are the cluster's Nodes, of which a login may
// reach another.
func (c *Connector) logInToOthers(ctx context.Context, signer ssh.Signer, list []nodes.New, named, all []FoundNode) error {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	why := make([]string, len(list))
	var wg sync.WaitGroup
	for i, n := range list {
		if n.Role != nodes.RoleControlPlane {
			wg.Go(func() { list[i].HostKey, why[i] = c.checkServer(ctx, signer, target(n), named[i], all) })
		}
	}
	wg.Wait()
	var problems []NodeProblem
	for i, w := range why {
		if w != "" {
			problems = append(problems, NodeProblem{i, list[i].Name, w})
		}
	}
	if len(problems) > 0 {
		return &NotConnectedError{Reason: "Velrod needs to log in to each node as root, at the server that runs its Node.", Nodes: problems}
	}
	return nil
}

// checkServer logs in to t and checks it reaches the server that runs fn, returning the host key the server presented,
// or why it didn't.
func (c *Connector) checkServer(ctx context.Context, signer ssh.Signer, t remote.Target, fn FoundNode, all []FoundNode) (ssh.PublicKey, string) {
	l, why := c.logIn(ctx, signer, t)
	if l == nil {
		return nil, why
	}
	defer l.Close()
	if l.server.Same(fn.Identity) {
		return l.hostKey, ""
	}
	if other := slices.IndexFunc(all, func(o FoundNode) bool { return l.server.Same(o.Identity) }); other != -1 {
		return nil, fmt.Sprintf("%s is the server that runs %s, not %s.", t.Address, all[other].Name, fn.Name)
	}
	return nil, fmt.Sprintf("%s isn't the server that runs %s, going by the machine ID and system UUID its Node reports.", t.Address, fn.Name)
}

func target(n nodes.New) remote.Target {
	return remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
}
