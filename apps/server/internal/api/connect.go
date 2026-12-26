package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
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

// ConnectCluster records a cluster Velrod didn't create, with its nodes, once it has read the cluster again from its
// control plane and logged in to each of its other nodes.
func (s *server) ConnectCluster(ctx context.Context, req ConnectClusterRequestObject) (ConnectClusterResponseObject, error) {
	n := clusters.New{Name: req.Body.Name}
	for _, node := range req.Body.Nodes {
		n.Nodes = append(n.Nodes, nodes.New{Role: nodes.Role(node.Role), Name: node.Name, Address: node.Address,
			SSHPort: valueOr(node.SSHPort, defaultSSHPort), SSHUser: node.SSHUser})
	}
	n, err := s.Connector.Connect(ctx, n)
	var c clusters.Cluster
	if err == nil {
		c, err = s.Clusters.Create(ctx, n)
	}
	if p, ok := invalidProblem("Invalid cluster", err); ok {
		return ConnectCluster400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if conflict, ok := clusterConflict(err); ok {
		p := problem(http.StatusConflict, "Cluster clashes with existing data", err.Error())
		p.Errors = &[]FieldError{conflict}
		return ConnectCluster409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if unread, ok := errors.AsType[*connect.UnreadError](err); ok {
		p := problem(http.StatusUnprocessableEntity, "Couldn't read the cluster", unread.Reason)
		return ConnectCluster422ApplicationProblemPlusJSONResponse{NotConnectedApplicationProblemPlusJSONResponse(p)}, nil
	}
	if refused, ok := errors.AsType[*connect.NotConnectedError](err); ok {
		p := problem(http.StatusUnprocessableEntity, "Couldn't connect the cluster", refused.Error())
		if len(refused.Nodes) > 0 {
			fields := make([]FieldError, len(refused.Nodes))
			for i, node := range refused.Nodes {
				fields[i] = FieldError{Field: fmt.Sprintf("nodes[%d]", node.Index), Message: node.Reason}
			}
			p.Errors = &fields
		}
		return ConnectCluster422ApplicationProblemPlusJSONResponse{NotConnectedApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return ConnectCluster201JSONResponse(toAPICluster(c)), nil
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
func omitEmpty[T comparable](v T) *T {
	var none T
	if v == none {
		return nil
	}
	return &v
}
