package nodes

import "testing"

func TestProgressStatus(t *testing.T) {
	checked := progress{check: "done", results: 30}
	for _, tc := range []struct {
		name string
		p    progress
		want Status
	}{
		{"never checked", progress{}, StatusNotChecked},
		{"check waiting", progress{check: "queued"}, StatusChecking},
		{"check running", progress{check: "running"}, StatusChecking},
		{"check couldn't run", progress{check: "failed"}, StatusChecksFailed},
		{"check found a failure", progress{check: "done", results: 30, resultsFailed: 1}, StatusChecksFailed},
		{"check passed", checked, StatusChecked},
		{"added after the check", progress{check: "done"}, StatusNotChecked},
		{"checks rolling back", progress{rollback: "running", rollbackStep: "checks", check: "done", results: 30}, StatusRollingBack},
		{"checks rollback failed", progress{rollback: "failed", rollbackStep: "checks", rollbackAfterCheck: true, check: "done", results: 30}, StatusRollbackFailed},
		{"checked again after a failed rollback", progress{rollback: "failed", rollbackStep: "checks", check: "done", results: 30}, StatusChecked},
		{"setup waiting", progress{setup: "queued", stages: 2, check: "done", results: 30}, StatusSettingUp},
		{"setup part way", progress{setup: "running", stages: 2, stagesDone: 1, check: "done", results: 30}, StatusSettingUp},
		{"set up", progress{setup: "done", stages: 2, stagesDone: 2}, StatusSetUp},
		{"set up in a setup that failed elsewhere", progress{setup: "failed", stages: 2, stagesDone: 2}, StatusSetUp},
		{"a stage failed", progress{setup: "failed", stages: 2, stagesDone: 1, stagesFailed: 1}, StatusSetupFailed},
		{"failed while others go on", progress{setup: "running", stages: 2, stagesFailed: 1}, StatusSetupFailed},
		{"setup stopped before the node", progress{setup: "failed", stages: 2}, StatusSetupFailed},
		{"setup rolling back", progress{rollback: "queued", rollbackStep: "setup", setup: "done", stages: 2, stagesDone: 2}, StatusRollingBack},
		{"setup rollback failed", progress{rollback: "failed", rollbackStep: "setup", rollbackAfterSetup: true, setup: "done", stages: 2, stagesDone: 2}, StatusRollbackFailed},
		{"set up again after a failed rollback", progress{rollback: "failed", rollbackStep: "setup", setup: "running", stages: 2}, StatusSettingUp},
		{"found set up as its cluster was connected", progress{connected: true}, StatusSetUp},
		{"connected, while its cluster rolls back the workers Velrod set up", progress{connected: true, rollback: "running", rollbackStep: "setup"}, StatusSetUp},
		{"connected, after its cluster's rollback failed", progress{connected: true, rollback: "failed", rollbackStep: "setup"}, StatusSetUp},
		{"connected, while it's taken out of the cluster", progress{connected: true, rollback: "queued", rollbackStep: "setup", ownRollback: true}, StatusRollingBack},
		{"connected, once taking it out failed", progress{connected: true, rollback: "failed", rollbackStep: "setup", ownRollback: true}, StatusRollbackFailed},
		{"upgrade waiting", progress{upgrade: true, setup: "queued", stages: 3}, StatusUpgrading},
		{"upgraded while others go on", progress{upgrade: true, setup: "running", stages: 3, stagesDone: 3}, StatusSetUp},
		{"an upgrade stage failed", progress{upgrade: true, setup: "running", stages: 3, stagesDone: 1, stagesFailed: 1}, StatusUpgradeFailed},
		{"upgrade stopped before the node", progress{upgrade: true, setup: "failed", stages: 3}, StatusUpgradeFailed},
		{"setup rolling back after an upgrade", progress{upgrade: true, rollback: "running", rollbackStep: "setup", setup: "done", stages: 3, stagesDone: 3}, StatusRollingBack},
		{"connected, while its cluster is upgraded", progress{connected: true, upgrade: true, setup: "running", stages: 3, stagesDone: 1}, StatusUpgrading},
		{"connected, once its cluster's upgrade failed on it", progress{connected: true, upgrade: true, setup: "failed", stages: 3, stagesFailed: 1}, StatusUpgradeFailed},
		{"connected, upgraded", progress{connected: true, upgrade: true, setup: "done", stages: 3, stagesDone: 3}, StatusSetUp},
		{"upgrade rolling back", progress{upgrade: true, rollback: "running", rollbackStep: "upgrade", setup: "done", stages: 3, stagesDone: 3}, StatusRollingBack},
		{"upgrade rollback failed", progress{upgrade: true, rollback: "failed", rollbackStep: "upgrade", rollbackAfterSetup: true, setup: "failed", stages: 3, stagesDone: 1}, StatusRollbackFailed},
		{"connected, while its cluster's upgrade is rolled back", progress{connected: true, upgrade: true, rollback: "running", rollbackStep: "upgrade", setup: "done", stages: 3, stagesDone: 3}, StatusRollingBack},
		{"connected, once its cluster's upgrade rollback failed", progress{connected: true, upgrade: true, rollback: "failed", rollbackStep: "upgrade", setup: "done", stages: 3, stagesDone: 3}, StatusRollbackFailed},
	} {
		if got := tc.p.status(); got != tc.want {
			t.Errorf("%s: status = %s, want %s", tc.name, got, tc.want)
		}
	}
}
