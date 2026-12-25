package nodes

// Status is where a node is, from the latest of the checks, setup and rollbacks that cover it.
type Status string

const (
	StatusNotChecked Status = "not-checked"
	StatusChecking   Status = "checking"
	// StatusChecksFailed means the latest check found a failure on the node, or couldn't run at all
	StatusChecksFailed   Status = "checks-failed"
	StatusChecked        Status = "checked"
	StatusSettingUp      Status = "setting-up"
	StatusSetUp          Status = "set-up"
	StatusSetupFailed    Status = "setup-failed"
	StatusUpgrading      Status = "upgrading"
	StatusUpgradeFailed  Status = "upgrade-failed"
	StatusRollingBack    Status = "rolling-back"
	StatusRollbackFailed Status = "rollback-failed"
)

// InCluster reports whether a node with the status is in its cluster's Kubernetes: set up, by Velrod or by whoever set
// up the cluster Velrod connected, or being upgraded, or not, with the rest of the cluster. One being checked, set up or
// rolled back isn't, or not yet.
func (s Status) InCluster() bool {
	return s == StatusSetUp || s == StatusUpgrading || s == StatusUpgradeFailed
}

// progress is how far a node got in its cluster's latest rollback, setup and check; a status is empty without one.
type progress struct {
	// connected is whether the node was set up by someone else, and in its cluster when Velrod connected it
	connected              bool
	rollback, rollbackStep string
	// ownRollback is whether the latest rollback is the node's own, rather than its whole cluster's
	ownRollback bool
	// Whether the latest rollback came after the latest setup, or check, so it's what the node was left by
	rollbackAfterSetup, rollbackAfterCheck bool
	setup                                  string
	stages, stagesDone, stagesFailed       int
	// upgrade is whether the latest setup run is an upgrade of the cluster
	upgrade                bool
	check                  string
	results, resultsFailed int
}

// status reads the node's status from its progress. A setup comes after the checks, and a rollback undoes either.
func (p progress) status() Status {
	switch {
	case p.connected:
		// Velrod found it set up: it neither checks nor sets it up, and its cluster's rollbacks of setup leave it as it is.
		// Its own, which takes it out of the cluster, says how that goes, until the node goes with it, and so does an
		// upgrade's, which restores it with the rest of the cluster.
		restores := p.ownRollback || p.rollbackStep == "upgrade"
		switch {
		case restores && (p.rollback == "queued" || p.rollback == "running"):
			return StatusRollingBack
		case restores && p.rollback == "failed":
			return StatusRollbackFailed
		case p.upgrade:
			// Velrod upgrades it with the rest of its cluster
			return p.runStatus()
		}
		return StatusSetUp
	case p.rollback == "queued" || p.rollback == "running":
		return StatusRollingBack
	case p.stages > 0:
		switch {
		case p.rollback == "failed" && p.rollbackStep != "checks" && p.rollbackAfterSetup:
			return StatusRollbackFailed
		}
		return p.runStatus()
	case p.check == "":
		return StatusNotChecked
	case p.rollback == "failed" && p.rollbackStep == "checks" && p.rollbackAfterCheck:
		return StatusRollbackFailed
	case p.check == "queued" || p.check == "running":
		return StatusChecking
	case p.check == "failed" || p.resultsFailed > 0:
		return StatusChecksFailed
	case p.results == 0:
		// Added after the latest check ran
		return StatusNotChecked
	}
	return StatusChecked
}

// runStatus is where the latest setup run left the node: through its stages, failed, or still going, in the words of
// a setup or an upgrade.
func (p progress) runStatus() Status {
	failed := p.stagesFailed > 0 || p.setup == "failed"
	switch {
	case p.stagesDone == p.stages:
		return StatusSetUp
	case p.upgrade && failed:
		return StatusUpgradeFailed
	case p.upgrade:
		return StatusUpgrading
	case failed:
		return StatusSetupFailed
	}
	return StatusSettingUp
}

// progressJoins adds each node's progress to a query of nodes as n. Only the latest rollback, setup and check that
// cover the node count, the whole cluster's or its own, each the newest by creation. The cluster's other
// runs, such as one that changes how public traffic comes in, say nothing of a node's own progress.
const progressJoins = `
	LEFT JOIN LATERAL (SELECT status, step, created_at, node_id IS NOT NULL AS own FROM rollbacks
		WHERE cluster_id = n.cluster_id AND (node_id IS NULL OR node_id = n.id) ORDER BY created_at DESC, id DESC LIMIT 1) rb ON true
	LEFT JOIN LATERAL (SELECT r.status, r.created_at, r.kind, count(st.stage) AS stages,
			count(*) FILTER (WHERE st.status = 'done') AS done, count(*) FILTER (WHERE st.status = 'failed') AS failed
		FROM (SELECT id, status, created_at, kind FROM setup_runs WHERE cluster_id = n.cluster_id AND (node_id IS NULL OR node_id = n.id) AND kind IN ('setup', 'upgrade')
			ORDER BY created_at DESC, id DESC LIMIT 1) r
		LEFT JOIN setup_stages st ON st.run_id = r.id AND st.node_id = n.id GROUP BY r.status, r.created_at, r.kind) su ON true
	LEFT JOIN LATERAL (SELECT r.status, r.created_at, count(res.position) AS results,
			count(*) FILTER (WHERE res.status = 'failed') AS failed
		FROM (SELECT id, status, created_at FROM precheck_runs WHERE cluster_id = n.cluster_id AND (node_id IS NULL OR node_id = n.id)
			ORDER BY created_at DESC, id DESC LIMIT 1) r
		LEFT JOIN precheck_results res ON res.run_id = r.id AND res.node_id = n.id GROUP BY r.status, r.created_at) pc ON true`

// progressColumns are the progress columns progressJoins adds, in the order scanNode reads them
const progressColumns = `coalesce(rb.status, ''), coalesce(rb.step, ''), coalesce(rb.own, false),
	coalesce(rb.created_at > su.created_at, false), coalesce(rb.created_at > pc.created_at, false),
	coalesce(su.status, ''), coalesce(su.stages, 0), coalesce(su.done, 0), coalesce(su.failed, 0), coalesce(su.kind = 'upgrade', false),
	coalesce(pc.status, ''), coalesce(pc.results, 0), coalesce(pc.failed, 0)`
