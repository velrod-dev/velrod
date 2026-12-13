package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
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

// StartUpgrade queues an upgrade of the cluster's Kubernetes, to its plan's target, or carries on with one that failed.
func (s *server) StartUpgrade(ctx context.Context, req StartUpgradeRequestObject) (StartUpgradeResponseObject, error) {
	mode := setup.UpgradeMode(req.Body.Mode)
	if mode != setup.UpgradeOneAtATime && mode != setup.UpgradeAllAtOnce {
		p := problem(http.StatusBadRequest, "Invalid upgrade", "The request has a field that isn't valid.")
		p.Errors = &[]FieldError{{Field: "mode", Message: "must be one-at-a-time or all-at-once"}}
		return StartUpgrade400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	r, err := s.Upgrades.Start(ctx, req.ClusterID, mode)
	conflict := func(title, detail string) (StartUpgradeResponseObject, error) {
		return StartUpgrade409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}, nil
	}
	if blocked, ok := errors.AsType[*setup.UpgradeBlockedError](err); ok {
		return conflict("Can't upgrade yet", blocked.Error())
	}
	if added, ok := errors.AsType[*setup.AddedSinceError](err); ok {
		return conflict("Added since", fmt.Sprintf("The upgrade that stopped doesn't cover %s, added to the cluster after it began. Remove %s "+
			"first, then carry the upgrade on or roll it back.", prose.JoinAnd(added.Nodes), prose.Agree(len(added.Nodes), "it", "them")))
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartUpgrade404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrUpToDate):
		return conflict("Up to date", "The cluster runs the newest release Velrod upgrades it to already.")
	case errors.Is(err, setup.ErrRollbackUnfinished):
		return conflict("Rollback unfinished", "Rolling the upgrade back failed part way, so nodes run either release. Roll it back again to carry on.")
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "Nodes of the cluster are being checked. Upgrade it once that's over.")
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The cluster, or a node joining it, is being set up. Upgrade it once that's over.")
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Rolling back", "The cluster, or one of its nodes, is being rolled back. Upgrade it once that's over.")
	case err != nil:
		return nil, err
	}
	return StartUpgrade202JSONResponse(toAPIUpgrade(r)), nil
}

// StartUpgradeRollback queues a rollback of the cluster's latest upgrade, which restores every node from its backup.
func (s *server) StartUpgradeRollback(ctx context.Context, req StartUpgradeRollbackRequestObject) (StartUpgradeRollbackResponseObject, error) {
	r, err := s.Upgrades.StartRollback(ctx, req.ClusterID)
	conflict := func(title, detail string) (StartUpgradeRollbackResponseObject, error) {
		return StartUpgradeRollback409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}, nil
	}
	if added, ok := errors.AsType[*setup.AddedSinceError](err); ok {
		return conflict("Added since", fmt.Sprintf("The upgrade's backup doesn't cover %s, added to the cluster after the upgrade began. "+
			"Remove %s first.", prose.JoinAnd(added.Nodes), prose.Agree(len(added.Nodes), "it", "them")))
	}
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return StartUpgradeRollback404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrNoRun):
		return conflict("Not upgraded", "The cluster hasn't been upgraded, so there's no upgrade to roll back.")
	case errors.Is(err, setup.ErrBackupGone):
		return conflict("Backup gone", "A later upgrade, rolled back since, replaced this upgrade's backup, so it can't be rolled back.")
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "Nodes of the cluster are being checked. Roll the upgrade back once that's over.")
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "A node is joining the cluster. Roll the upgrade back once that's over.")
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Already rolling back", "The cluster, or one of its nodes, is being rolled back already; follow that rollback instead.")
	case err != nil:
		return nil, err
	}
	return StartUpgradeRollback202JSONResponse(toAPIRollback(r)), nil
}

// GetLatestUpgrade reads the cluster's latest upgrade, with each node's stages.
func (s *server) GetLatestUpgrade(ctx context.Context, req GetLatestUpgradeRequestObject) (GetLatestUpgradeResponseObject, error) {
	r, err := s.Upgrades.Latest(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrNoRun) {
		p := problem(http.StatusNotFound, "No upgrade", "The cluster hasn't been upgraded, or no such cluster exists.")
		return GetLatestUpgrade404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetLatestUpgrade200JSONResponse(toAPIUpgrade(r)), nil
}

func toAPIUpgrade(r setup.UpgradeRun) UpgradeRun {
	run := toAPISetup(r.Run)
	return UpgradeRun{ID: run.ID, ClusterID: run.ClusterID, Status: run.Status, Error: run.Error, CreatedAt: run.CreatedAt,
		StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Nodes: run.Nodes, RequestedBy: run.RequestedBy,
		FromRelease: "v" + r.From, ToRelease: "v" + r.To, Mode: UpgradeMode(r.Mode), BackupKept: r.BackupKept}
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
