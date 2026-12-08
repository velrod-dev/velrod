package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/connect"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// DiscoverCluster logs in to the control plane of a cluster Velrod didn't create, and reads the cluster.
func (s *server) DiscoverCluster(ctx context.Context, req DiscoverClusterRequestObject) (DiscoverClusterResponseObject, error) {
	b := req.Body
	login, err := nodes.Login(b.Address, valueOr(b.SSHPort, defaultSSHPort), b.SSHUser)
	if p, ok := invalidProblem("Invalid login", err); ok {
		return DiscoverCluster400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	f, err := s.Connector.Discover(ctx, login)
	if unread, ok := errors.AsType[*connect.UnreadError](err); ok {
		p := problem(http.StatusUnprocessableEntity, "Couldn't read the cluster", unread.Reason)
		return DiscoverCluster422ApplicationProblemPlusJSONResponse{UnreadableApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return DiscoverCluster200JSONResponse(toAPIDiscovered(f)), nil
}

func toAPIDiscovered(f connect.Found) DiscoveredCluster {
	out := DiscoveredCluster{
		Name:                   f.Name,
		Release:                f.Release,
		KubernetesVersion:      f.KubernetesVersion,
		ContainerRuntime:       omitEmpty(ContainerRuntime(f.ContainerRuntime)),
		Cni:                    omitEmpty(CNI(f.CNI)),
		PodNetworkCidr:         omitEmpty(f.PodNetworkCIDR),
		ServiceCidr:            f.ServiceCIDR,
		DNSDomain:              f.DNSDomain,
		ControlPlaneEndpoint:   omitEmpty(f.ControlPlaneEndpoint),
		ScheduleOnControlPlane: f.ScheduleOnControlPlane,
		Nodes:                  make([]DiscoveredNode, len(f.Nodes)),
		// An empty list rather than null, as the contract has it
		Problems: append([]string{}, f.Problems...),
	}
	for i, n := range f.Nodes {
		out.Nodes[i] = DiscoveredNode{Name: n.Name, Role: NodeRole(n.Role), InternalIP: omitEmpty(n.InternalIP), Ready: n.Ready}
	}
	return out
}

// omitEmpty is s, or nil to leave the field out when it's empty.
func omitEmpty[T ~string](s T) *T {
	if s == "" {
		return nil
	}
	return &s
}
