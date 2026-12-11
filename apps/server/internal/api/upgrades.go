package api

import (
	"context"
	"errors"

	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// GetUpgradePlan reads what upgrading the cluster's Kubernetes would do, from its nodes.
func (s *server) GetUpgradePlan(ctx context.Context, req GetUpgradePlanRequestObject) (GetUpgradePlanResponseObject, error) {
	p, err := s.Upgrades.Plan(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrClusterNotFound) {
		return GetUpgradePlan404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetUpgradePlan200JSONResponse(toAPIUpgradePlan(p)), nil
}

func toAPIUpgradePlan(p setup.UpgradePlan) UpgradePlan {
	out := UpgradePlan{
		Release: release(p.Release),
		Target:  release(p.Target),
		Nodes:   make([]UpgradePlanNode, len(p.Nodes)),
		// Empty lists rather than null, as the contract has them
		Problems: append([]string{}, p.Problems...),
		Warnings: make([]UpgradeWarning, len(p.Warnings)),
	}
	for i, n := range p.Nodes {
		out.Nodes[i] = UpgradePlanNode{ID: n.ID, Name: n.Name, Role: NodeRole(n.Role), Kubelet: release(n.Kubelet)}
	}
	for i, w := range p.Warnings {
		out.Warnings[i] = UpgradeWarning{Mode: omitEmpty(UpgradeMode(w.Mode)), Message: w.Message}
	}
	return out
}

// release writes a release as the API does, like v1.37.3, or nil to leave it out when it's unknown.
func release(r string) *string {
	if r == "" {
		return nil
	}
	return omitEmpty("v" + r)
}
