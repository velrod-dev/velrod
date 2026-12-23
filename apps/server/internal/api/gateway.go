package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// GetGateway reads how public traffic reaches the cluster.
func (s *server) GetGateway(ctx context.Context, req GetGatewayRequestObject) (GetGatewayResponseObject, error) {
	g, err := s.gateway(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrClusterNotFound) {
		return GetGateway404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetGateway200JSONResponse(g), nil
}

// gateway reads how public traffic reaches the cluster, with what its services' domains go by.
func (s *server) gateway(ctx context.Context, clusterID uuid.UUID) (Gateway, error) {
	g, err := s.Gateways.Get(ctx, clusterID)
	if err != nil {
		return Gateway{}, err
	}
	in, err := s.Domains.InCluster(ctx, clusterID)
	return toAPIGateway(g, in), err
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

// ChangeGateway queues a run that brings public traffic into the cluster through the nodes named, or with none, takes it
// out.
func (s *server) ChangeGateway(ctx context.Context, req ChangeGatewayRequestObject) (ChangeGatewayResponseObject, error) {
	conflict := func(title, detail string) (ChangeGatewayResponseObject, error) {
		return ChangeGateway409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}, nil
	}
	invalid := func(message string) (ChangeGatewayResponseObject, error) {
		p := problem(http.StatusBadRequest, "Invalid nodes", "The request has a field that isn't valid.")
		p.Errors = &[]FieldError{{Field: "nodeIds", Message: message}}
		return ChangeGateway400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	// Only a list that's there and empty takes public traffic out
	if req.Body == nil || req.Body.NodeIds == nil {
		return invalid("must list the nodes, or be an empty list to turn public traffic off")
	}
	err := s.Gateways.Change(ctx, req.ClusterID, req.Body.NodeIds)
	if blocked, ok := errors.AsType[*setup.GatewayBlockedError](err); ok {
		return conflict("Can't take public traffic yet", blocked.Error())
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return ChangeGateway404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrNodeNotFound):
		return invalid("must be nodes of the cluster")
	case errors.Is(err, setup.ErrNoGateway):
		return conflict("No public traffic", "Public traffic doesn't come into the cluster, so there's nothing to turn off.")
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "Nodes of the cluster are being checked. Try again once that's over.")
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "A node is joining the cluster. Try again once that's over.")
	case err != nil:
		return nil, err
	}
	g, err := s.gateway(ctx, req.ClusterID)
	if err != nil {
		return nil, err
	}
	return ChangeGateway202JSONResponse(g), nil
}

func toAPIGateway(g setup.Gateway, in domains.InCluster) Gateway {
	out := Gateway{Installed: g.Installed, Outdated: g.Outdated, Nodes: make([]GatewayNode, len(g.Nodes)),
		Domains: in.Count, SuggestedCertificate: DomainCertificate(in.Suggested), Authority: omitEmpty(in.Authority)}
	if b := in.Base; b != nil {
		out.BaseDomain = &BaseDomain{Domain: b.Domain, Certificate: DomainCertificate(b.Certificate), Records: toAPIRecords(b.Records), DNS: toAPIDNS(b.DNS), Generated: b.Generated}
	}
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
		out.Installs[i] = GatewayRelease{Name: r.Name, Version: r.Version}
	}
	return out
}

func addressStrings(list []netip.Addr) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.String()
	}
	return out
}
