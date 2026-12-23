package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// GetGateway reads how public traffic reaches the cluster.
func (s *server) GetGateway(ctx context.Context, req GetGatewayRequestObject) (GetGatewayResponseObject, error) {
	g, err := s.Gateways.Get(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrClusterNotFound) {
		return GetGateway404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetGateway200JSONResponse(toAPIGateway(g)), nil
}

// GetGatewayPlan reads what bringing public traffic into the cluster would do, from its nodes.
func (s *server) GetGatewayPlan(ctx context.Context, req GetGatewayPlanRequestObject) (GetGatewayPlanResponseObject, error) {
	p, err := s.Gateways.Plan(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrClusterNotFound) {
		return GetGatewayPlan404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetGatewayPlan200JSONResponse(toAPIGatewayPlan(p)), nil
}

// StartGateway queues a run that brings public traffic into the cluster through the nodes named, or changes them.
func (s *server) StartGateway(ctx context.Context, req StartGatewayRequestObject) (StartGatewayResponseObject, error) {
	invalid := func(message string) (StartGatewayResponseObject, error) {
		p := problem(http.StatusBadRequest, "Invalid nodes", "The request has a field that isn't valid.")
		p.Errors = &[]FieldError{{Field: "nodeIds", Message: message}}
		return StartGateway400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	conflict := func(title, detail string) (StartGatewayResponseObject, error) {
		return StartGateway409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}, nil
	}
	g, err := s.Gateways.Start(ctx, req.ClusterID, req.Body.NodeIds)
	if blocked, ok := errors.AsType[*setup.GatewayBlockedError](err); ok {
		return conflict("Can't take public traffic yet", blocked.Error())
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartGateway404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrNoGatewayNodes):
		return invalid("must name at least one node")
	case errors.Is(err, setup.ErrNodeNotFound):
		return invalid("must be nodes of the cluster")
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "Nodes of the cluster are being checked. Try again once that's over.")
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "A node is joining the cluster. Try again once that's over.")
	case err != nil:
		return nil, err
	}
	return StartGateway202JSONResponse(toAPIGateway(g)), nil
}

// StartGatewayRollback queues taking public traffic out of the cluster.
func (s *server) StartGatewayRollback(ctx context.Context, req StartGatewayRollbackRequestObject) (StartGatewayRollbackResponseObject, error) {
	r, err := s.Gateways.StartRollback(ctx, req.ClusterID)
	conflict := func(title, detail string) (StartGatewayRollbackResponseObject, error) {
		return StartGatewayRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}, nil
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartGatewayRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrNoGateway):
		return conflict("No public traffic", "Public traffic doesn't come into the cluster, so there's nothing to turn off.")
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "Nodes of the cluster are being checked. Try again once that's over.")
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "A node is joining the cluster. Try again once that's over.")
	case err != nil:
		return nil, err
	}
	return StartGatewayRollback202JSONResponse(toAPIRollback(r)), nil
}

func toAPIGateway(g setup.Gateway) Gateway {
	out := Gateway{On: g.On, Installed: g.Installed, Outdated: g.Outdated, Nodes: make([]GatewayNode, len(g.Nodes))}
	for i, n := range g.Nodes {
		out.Nodes[i] = GatewayNode{ID: n.ID, Addresses: addressStrings(n.Addresses)}
	}
	if g.Run != nil {
		run := toAPISetup(*g.Run)
		out.Run = &run
	}
	return out
}

func toAPIGatewayPlan(p setup.GatewayPlan) GatewayPlan {
	out := GatewayPlan{
		Nodes:    make([]GatewayPlanNode, len(p.Nodes)),
		Installs: make([]GatewayRelease, len(p.Installs)),
		// Empty lists rather than null, as the contract has them
		Problems: append([]string{}, p.Problems...),
		Notes:    append([]string{}, p.Notes...),
	}
	for i, n := range p.Nodes {
		out.Nodes[i] = GatewayPlanNode{ID: n.ID, Name: n.Name, Role: NodeRole(n.Role), Addresses: addressStrings(n.Addresses),
			Problem: omitEmpty(n.Problem), Suggested: n.Suggested}
	}
	for i, r := range p.Installs {
		out.Installs[i] = toAPIGatewayRelease(r)
	}
	return out
}

func toAPIGatewayRelease(r gateway.Release) GatewayRelease {
	return GatewayRelease{Name: r.Name, Version: r.Version}
}

func addressStrings(list []netip.Addr) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.String()
	}
	return out
}
