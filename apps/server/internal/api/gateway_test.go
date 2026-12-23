package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

type fakeGateways struct {
	gateway setup.Gateway
	plan    setup.GatewayPlan
	err     error
	picked  []uuid.UUID
}

func (f *fakeGateways) Get(context.Context, uuid.UUID) (setup.Gateway, error) {
	return f.gateway, f.err
}

func (f *fakeGateways) Plan(context.Context, uuid.UUID) (setup.GatewayPlan, error) {
	return f.plan, f.err
}

func (f *fakeGateways) Change(_ context.Context, _ uuid.UUID, nodeIDs []uuid.UUID) (setup.Gateway, error) {
	f.picked = nodeIDs
	return f.gateway, f.err
}

func TestGetGateway(t *testing.T) {
	path := "/api/v1/clusters/" + uuid.NewString() + "/gateway"
	gateways := &fakeGateways{}
	has := func(name, path string, want ...string) {
		t.Helper()
		rec := do(t, handler(Stores{Gateways: gateways}), http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		for _, w := range want {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("%s: body lacks %s: %s", name, w, rec.Body.String())
			}
		}
	}
	has("off", path, `"installed":false`, `"nodes":[]`)
	w1 := uuid.New()
	gateways.gateway = setup.Gateway{Installed: true, Nodes: []setup.GatewayNode{{ID: w1, Addresses: []netip.Addr{netip.MustParseAddr("203.0.113.7")}}, {ID: uuid.New()}},
		Run: &setup.Run{ID: uuid.New(), Status: setup.RunDone, Nodes: []setup.NodeStages{{NodeID: w1, Stages: []setup.Stage{{ID: setup.StagePorts, Title: "Ports", Status: setup.StageDone}}}}}}
	has("on", path, `"installed":true`, `"addresses":["203.0.113.7"]`, `"addresses":[]`, `"stage":"ports"`)
	gateways.plan = setup.GatewayPlan{Nodes: []setup.GatewayPlanNode{{ID: w1, Name: "worker-1", Role: nodes.RoleWorker, Suggested: true}, {ID: uuid.New(), Name: "worker-2", Role: nodes.RoleWorker, Problem: "Its Node isn't Ready."}},
		Installs: []gateway.Release{gateway.EnvoyGateway}}
	has("the plan", path+"-plan", `"problems":[]`, `"notes":[]`, `"suggested":true`, `"problem":"Its Node isn't Ready."`, `"name":"Envoy Gateway"`)

	gateways.err = setup.ErrClusterNotFound
	for _, p := range []string{path, path + "-plan"} {
		if rec := do(t, handler(Stores{Gateways: gateways}), http.MethodGet, p, ""); rec.Code != http.StatusNotFound {
			t.Errorf("an unknown cluster at %s: %d", p, rec.Code)
		}
	}
}

func TestChangeGateway(t *testing.T) {
	path := "/api/v1/clusters/" + uuid.NewString() + "/gateway"
	w1, w2 := uuid.New(), uuid.New()
	gateways := &fakeGateways{}
	change := func(ids ...uuid.UUID) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"nodeIds": append([]uuid.UUID{}, ids...)})
		if rec := do(t, handler(Stores{Gateways: gateways}), http.MethodPut, path, string(body)); rec.Code != http.StatusAccepted || !slices.Equal(gateways.picked, ids) {
			t.Errorf("%d, picked %v", rec.Code, gateways.picked)
		}
	}
	change(w1, w2)
	change()
	// Turning it off takes an empty list, so a field left out, or misspelled, never does
	for _, body := range []string{`{}`, `{"nodeIds":null}`, `{"nodes":["` + w1.String() + `"]}`} {
		gateways.picked = []uuid.UUID{w1}
		if rec := do(t, handler(Stores{Gateways: gateways}), http.MethodPut, path, body); rec.Code != http.StatusBadRequest || len(gateways.picked) != 1 {
			t.Errorf("%s: %d, picked %v", body, rec.Code, gateways.picked)
		}
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		title  string
	}{
		{"another cluster's node", setup.ErrNodeNotFound, http.StatusBadRequest, "Invalid nodes"},
		{"problems in the way", &setup.GatewayBlockedError{Problems: []string{"kube-proxy runs in IPVS mode."}}, http.StatusConflict, "Can't take public traffic yet"},
		{"turning off what's off", setup.ErrNoGateway, http.StatusConflict, "No public traffic"},
		{"a run under way", scope.ErrChangingGateway, http.StatusConflict, "Changing public traffic"},
		{"a node joining", scope.ErrSettingUp, http.StatusConflict, "Setting up"},
		{"nodes being checked", scope.ErrChecking, http.StatusConflict, "Checking"},
		{"an upgrade under way", scope.ErrUpgrading, http.StatusConflict, "Upgrading"},
		{"an unknown cluster", setup.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Gateways: &fakeGateways{err: tc.err}}), http.MethodPut, path, `{"nodeIds":["`+w1.String()+`"]}`)
			if rec.Code != tc.status || decodeProblem(t, rec).Title != tc.title {
				t.Errorf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// Other operations say so too when they'd get in the way of one, or leave the cluster with no way in.
func TestGatewayInTheWayOfOthers(t *testing.T) {
	for err, title := range map[error]string{scope.ErrChangingGateway: "Changing public traffic", setup.ErrOnlyWayIn: "The only way in"} {
		if got, detail := clusterBusy(err); got != title || detail == "" {
			t.Errorf("%v: %q, %q", err, got, detail)
		}
	}
}
