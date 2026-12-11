package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

type fakeUpgrades struct {
	plan setup.UpgradePlan
	err  error
}

func (f *fakeUpgrades) Plan(context.Context, uuid.UUID) (setup.UpgradePlan, error) {
	return f.plan, f.err
}

func TestGetUpgradePlan(t *testing.T) {
	cp := uuid.New()
	upgrades := &fakeUpgrades{plan: setup.UpgradePlan{Release: "1.37.3", Target: "1.37.4",
		Nodes:    []setup.UpgradeNode{{ID: cp, Name: "cp-1", Role: nodes.RoleControlPlane, Kubelet: "1.37.3"}, {ID: uuid.New(), Name: "worker-1", Role: nodes.RoleWorker}},
		Warnings: []setup.UpgradeWarning{{Message: "Both."}, {Mode: setup.UpgradeOneAtATime, Message: "One at a time."}}}}
	rec := do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrade-plan", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	// Releases as the API writes them; an empty list rather than null; a warning for both modes names none
	for _, want := range []string{`"release":"v1.37.3"`, `"target":"v1.37.4"`, `"problems":[]`, `"kubelet":"v1.37.3"`, `{"message":"Both."}`,
		`{"message":"One at a time.","mode":"one-at-a-time"}`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %s: %s", want, rec.Body.String())
		}
	}
	var p UpgradePlan
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Nodes[1].Kubelet != nil || p.Nodes[0].ID != cp {
		t.Errorf("plan = %+v, %v", p, err)
	}

	// Up to date, and unknown
	upgrades.plan = setup.UpgradePlan{Release: "1.37.4"}
	rec = do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrade-plan", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "target") || !strings.Contains(rec.Body.String(), `"nodes":[]`) {
		t.Errorf("up to date: %d %s", rec.Code, rec.Body.String())
	}
	upgrades.err = setup.ErrClusterNotFound
	rec = do(t, handler(Stores{Upgrades: upgrades}), http.MethodGet, "/api/v1/clusters/"+uuid.NewString()+"/upgrade-plan", "")
	if rec.Code != http.StatusNotFound || decodeProblem(t, rec).Title != "Cluster not found" {
		t.Errorf("unknown cluster: %d %s", rec.Code, rec.Body.String())
	}
}
