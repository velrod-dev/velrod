package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

type fakeServices struct {
	list     []services.Service
	releases []services.Release
	vars     map[string]string
	err      error

	created    services.New
	from       services.FromTemplate
	connection services.Connection
	bucket     services.BucketConnection
	rotated    uuid.UUID
	changed    services.Change
	setVars    []services.Variable
	deployed   []uuid.UUID
	only       []uuid.UUID
	discarded  []services.Discard
	redeployed uuid.UUID
	placements []services.Placement
	layoutFor  uuid.UUID
	cancelled  uuid.UUID
	deleted    uuid.UUID
	events     []services.Event
	// volume is what was last asked of its volumes, and withVolumes whether they were to go with it
	volume      volumes.New
	withVolumes bool
}

func (f *fakeServices) Create(_ context.Context, projectID uuid.UUID, n services.New) (services.Service, error) {
	f.created = n
	return services.Service{ID: uuid.New(), ProjectID: projectID, Name: n.Name, Settings: n.Settings}, f.err
}

func (f *fakeServices) CreateFrom(_ context.Context, projectID uuid.UUID, from services.FromTemplate) ([]services.Service, error) {
	f.from = from
	return []services.Service{{ID: uuid.New(), ProjectID: projectID, Name: from.Name}}, f.err
}

func (f *fakeServices) AddVariables(_ context.Context, _ uuid.UUID, items []services.Variable) (map[string]string, error) {
	f.setVars = items
	return f.vars, f.err
}

func (f *fakeServices) BucketConnection(context.Context, uuid.UUID) (services.BucketConnection, error) {
	return f.bucket, f.err
}

func (f *fakeServices) RotateKey(_ context.Context, id uuid.UUID) (services.Service, error) {
	f.rotated = id
	return testBucket, f.err
}

func (f *fakeServices) Connection(context.Context, uuid.UUID) (services.Connection, error) {
	return f.connection, f.err
}

func (f *fakeServices) List(context.Context, uuid.UUID) ([]services.Service, error) {
	return f.list, f.err
}

func (f *fakeServices) All(context.Context) ([]services.Service, error) { return f.list, f.err }

func (f *fakeServices) Get(_ context.Context, id uuid.UUID) (services.Service, error) {
	for _, s := range f.list {
		if s.ID == id {
			return s, nil
		}
	}
	return services.Service{}, services.ErrNotFound
}

func (f *fakeServices) Update(ctx context.Context, id uuid.UUID, c services.Change) (services.Service, error) {
	f.changed = c
	if f.err != nil {
		return services.Service{}, f.err
	}
	return f.Get(ctx, id)
}

func (f *fakeServices) SetLayout(_ context.Context, projectID uuid.UUID, placements []services.Placement) error {
	f.layoutFor = projectID
	f.placements = placements
	return f.err
}

func (f *fakeServices) AddVolume(ctx context.Context, id uuid.UUID, n volumes.New) (services.Service, error) {
	f.volume = n
	s, err := f.Get(ctx, id)
	return s, cmp.Or(f.err, err)
}

func (f *fakeServices) Mount(ctx context.Context, id, volume uuid.UUID, path string) (services.Service, error) {
	f.volume = volumes.New{Kept: &volume, Path: path}
	s, err := f.Get(ctx, id)
	return s, cmp.Or(f.err, err)
}

func (f *fakeServices) Unmount(ctx context.Context, id, volume uuid.UUID) (services.Service, error) {
	f.volume = volumes.New{Kept: &volume}
	s, err := f.Get(ctx, id)
	return s, cmp.Or(f.err, err)
}

func (f *fakeServices) MoveVolumes(ctx context.Context, id, node uuid.UUID) (services.Service, error) {
	f.volume = volumes.New{Node: &node}
	s, err := f.Get(ctx, id)
	s.MoveTo = &services.Destination{Node: node, Name: "w-2"}
	s.Changes = []services.StagedChange{{What: services.ChangedNode, Kind: services.Changed, Name: "w-2"}}
	return s, cmp.Or(f.err, err)
}

func (f *fakeServices) Delete(ctx context.Context, id uuid.UUID, withVolumes bool) (services.Service, error) {
	f.withVolumes = withVolumes
	s, err := f.Get(ctx, id)
	s.Deleting = true
	return s, err
}

func (f *fakeServices) Variables(ctx context.Context, id uuid.UUID) (map[string]string, error) {
	_, err := f.Get(ctx, id)
	return f.vars, err
}

func (f *fakeServices) SetVariables(_ context.Context, _ uuid.UUID, items []services.Variable) (map[string]string, error) {
	f.setVars = items
	return f.vars, f.err
}

func (f *fakeServices) SharedVariables(_ context.Context, projectID uuid.UUID) (map[string]string, error) {
	if projectID != testProject.ID {
		return nil, services.ErrProjectNotFound
	}
	return f.vars, f.err
}

func (f *fakeServices) SetSharedVariables(ctx context.Context, projectID uuid.UUID, items []services.Variable) (map[string]string, error) {
	f.setVars = items
	return f.SharedVariables(ctx, projectID)
}

func (f *fakeServices) LoginFor(_ context.Context, id uuid.UUID, _ string) (*images.Login, error) {
	if len(f.list) == 0 || f.list[0].ID != id {
		return nil, services.ErrNotFound
	}
	return &images.Login{Username: "saved"}, nil
}

func (f *fakeServices) DeployProject(_ context.Context, _ uuid.UUID, only []uuid.UUID) ([]services.Release, error) {
	f.only = only
	return f.releases, f.err
}

func (f *fakeServices) Discard(_ context.Context, _ uuid.UUID, only []services.Discard) ([]services.Service, error) {
	f.discarded = only
	return f.list, f.err
}

func (f *fakeServices) Deploy(_ context.Context, ids []uuid.UUID) ([]services.Release, error) {
	f.deployed = ids
	if f.err != nil {
		return nil, f.err
	}
	return []services.Release{{ID: uuid.New(), ServiceID: ids[0], Number: 4, Status: services.ReleaseQueued}}, nil
}

func (f *fakeServices) Redeploy(_ context.Context, releaseID uuid.UUID) (services.Release, error) {
	f.redeployed = releaseID
	return services.Release{ID: uuid.New(), Number: 5, Status: services.ReleaseQueued, RedeployOf: &releaseID, RedeployOfNumber: 2}, f.err
}

func (f *fakeServices) Releases(ctx context.Context, serviceID uuid.UUID, _ int) ([]services.Release, error) {
	_, err := f.Get(ctx, serviceID)
	return f.releases, err
}

func (f *fakeServices) Release(_ context.Context, id uuid.UUID) (services.Release, error) {
	for _, r := range f.releases {
		if r.ID == id {
			return r, nil
		}
	}
	return services.Release{}, services.ErrReleaseNotFound
}

func (f *fakeServices) Logs(context.Context, uuid.UUID, int64, int) ([]runlog.Line, error) {
	return nil, nil
}

func (f *fakeServices) Cancel(_ context.Context, id uuid.UUID) (services.Release, error) {
	f.cancelled = id
	if f.err != nil {
		return services.Release{}, f.err
	}
	return f.Release(context.Background(), id)
}

func (f *fakeServices) DeleteRelease(_ context.Context, id uuid.UUID) error {
	f.deleted = id
	return f.err
}

func (f *fakeServices) DeleteEvent(_ context.Context, _, id uuid.UUID) error {
	f.deleted = id
	return f.err
}

func (f *fakeServices) ClearEvents(ctx context.Context, serviceID uuid.UUID) error {
	_, err := f.Get(ctx, serviceID)
	return err
}

func (f *fakeServices) Events(ctx context.Context, serviceID uuid.UUID, _ int) ([]services.Event, error) {
	_, err := f.Get(ctx, serviceID)
	return f.events, err
}

type fakeImages struct {
	image images.Image
	err   error
	arch  string
	login *images.Login
}

func (f *fakeImages) Read(_ context.Context, _ string, login *images.Login, arch string) (images.Image, error) {
	f.arch, f.login = arch, login
	return f.image, f.err
}

var (
	testServiceID = uuid.MustParse("01a2a0c1-5b6e-7a0e-9d43-6f0c1f2d3e4a")
	testService   = services.Service{
		ID: testServiceID, ProjectID: testProject.ID, Name: "API", Hostname: "api",
		Position:  services.Position{X: 320, Y: 224},
		CreatedBy: actor.Actor{Name: "Ada"}, CreatedAt: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC),
		Settings: services.Settings{Image: "nginx:1.29", Ports: []services.Port{{Number: 80}}, CPU: 250, Memory: 512, Replicas: 2},
		Live:     &testRelease, Latest: &testRelease, Staged: true,
		Status: &services.Status{Desired: 2, Ready: 1, Replicas: []services.Replica{
			{Name: "api-7c9-abc", Node: "worker-1", Ready: true, Release: 2},
			{Name: "api-7c9-def", Reason: "CrashLoopBackOff", Restarts: 3, Release: 2},
		}},
	}
	testRelease = services.Release{
		ID: uuid.MustParse("01a2a0c1-5b6f-7c11-8a55-0e9b8c7d6f5e"), ServiceID: testServiceID, Number: 2, Status: services.ReleaseLive,
		Settings: services.Settings{Image: "nginx:1.29", Ports: []services.Port{{Number: 8080, OnNodes: true}, {Number: 80, OnNodes: true}}},
		Image:    "docker.io/library/nginx:1.29@sha256:abc", NodePorts: map[int]int{8080: 31002, 80: 31001},
	}
)

func TestListAndGetServices(t *testing.T) {
	h := handler(Stores{Projects: &fakeProjects{list: []projects.Project{testProject}}, Services: &fakeServices{list: []services.Service{testService}}})
	rec := do(t, h, http.MethodGet, "/api/v1/projects/"+testProject.ID.String()+"/services", "")
	var list ServiceList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusOK || err != nil || len(list.Items) != 1 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	got := list.Items[0]
	if got.Name != "API" || *got.CreatedBy != "Ada" || !got.Staged || got.Live == nil || got.Status == nil || got.Status.Ready != 1 ||
		got.Position != (ServicePosition{X: 320, Y: 224}) {
		t.Errorf("listed %+v", got)
	}
	// Node ports come as a list by port, and a replica's empty fields are left out
	if ports := *got.Live.NodePorts; !slices.Equal(ports, []NodePort{{Port: 80, NodePort: 31001}, {Port: 8080, NodePort: 31002}}) {
		t.Errorf("node ports %+v", ports)
	}
	if r := got.Status.Replicas[1]; r.Node != nil || *r.Reason != "CrashLoopBackOff" || r.Restarts != 3 {
		t.Errorf("replica %+v", r)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/services", ""); rec.Code != http.StatusOK || !json.Valid(rec.Body.Bytes()) {
		t.Errorf("every project's: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/projects/"+uuid.NewString()+"/services", ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown project's services: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/services/"+testService.ID.String(), ""); rec.Code != http.StatusOK {
		t.Errorf("get: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/services/"+uuid.NewString(), ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown service: status %d", rec.Code)
	}
}

func TestCreateService(t *testing.T) {
	const body = `{"name":"API","settings":{"image":"nginx:1.29","ports":[{"number":80,"onNodes":false}],"health":"","cpu":250,"memory":512,"replicas":1},
		"variables":{"MODE":"live"},"login":{"username":"ada","password":"s3cret"}}`
	path := "/api/v1/projects/" + testProject.ID.String() + "/services"
	store := &fakeServices{}
	rec := do(t, handler(Stores{Services: store}), http.MethodPost, path, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	// It deploys unless asked not to
	if n := store.created; !n.Deploy || n.Variables["MODE"] != "live" || n.Login.Password != "s3cret" || n.Settings.Ports[0].Number != 80 {
		t.Errorf("store got %+v", n)
	}

	for _, c := range []struct {
		name       string
		err        error
		wantStatus int
		wantFields []string
	}{
		{"invalid", &validation.Error{Fields: []validation.FieldError{{Field: "settings.memory", Message: "must be between 16 and 262144 MiB"}}},
			http.StatusBadRequest, []string{"settings.memory"}},
		{"a name taken", services.ErrNameTaken, http.StatusConflict, []string{"name"}},
		{"a project being deleted", services.ErrDeleting, http.StatusConflict, nil},
		{"no such project", services.ErrProjectNotFound, http.StatusNotFound, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Services: &fakeServices{err: c.err}}), http.MethodPost, path, body)
			p := decodeProblem(t, rec)
			if rec.Code != c.wantStatus || !slices.Equal(fieldNames(p), c.wantFields) {
				t.Errorf("status %d with fields %v, want %d with %v (body %s)", rec.Code, fieldNames(p), c.wantStatus, c.wantFields, rec.Body.String())
			}
		})
	}
}

func TestChangeServices(t *testing.T) {
	store := &fakeServices{list: []services.Service{testService}}
	h := handler(Stores{Services: store})
	path := "/api/v1/services/" + testService.ID.String()

	if rec := do(t, h, http.MethodPatch, path, `{"removeLogin":true}`); rec.Code != http.StatusOK || !store.changed.RemoveLogin ||
		store.changed.Settings != nil || store.changed.Name != nil {
		t.Errorf("update: status %d, store got %+v", rec.Code, store.changed)
	}
	store.err = services.ErrDeleting
	if rec := do(t, h, http.MethodPatch, path, `{"name":"Late"}`); rec.Code != http.StatusConflict {
		t.Errorf("updating one being deleted: status %d", rec.Code)
	}
	store.err = nil

	rec := do(t, h, http.MethodDelete, path, "")
	var deleting Service
	if err := json.Unmarshal(rec.Body.Bytes(), &deleting); rec.Code != http.StatusAccepted || err != nil || !deleting.Deleting {
		t.Errorf("delete: status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateProjectLayout(t *testing.T) {
	store := &fakeServices{}
	h := handler(Stores{Services: store})
	path := "/api/v1/projects/" + testProject.ID.String() + "/layout"
	body := `{"items":[{"serviceId":"` + testServiceID.String() + `","position":{"x":320,"y":-16}}]}`
	rec := do(t, h, http.MethodPut, path, body)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	want := []services.Placement{{ServiceID: testServiceID, Position: services.Position{X: 320, Y: -16}}}
	if store.layoutFor != testProject.ID || !slices.Equal(store.placements, want) {
		t.Errorf("store got project %v and %+v, want %v and %+v", store.layoutFor, store.placements, testProject.ID, want)
	}
	// An empty list is a valid no-op
	if rec := do(t, h, http.MethodPut, path, `{"items":[]}`); rec.Code != http.StatusNoContent || store.placements == nil || len(store.placements) != 0 {
		t.Errorf("empty: status %d, store got %+v", rec.Code, store.placements)
	}

	for _, c := range []struct {
		name       string
		err        error
		wantStatus int
		wantFields []string
	}{
		{"bad grid", &validation.Error{Fields: []validation.FieldError{{Field: "items[0].x", Message: "must be a multiple of 16"}}},
			http.StatusBadRequest, []string{"items[0].x"}},
		{"unknown service", &validation.Error{Fields: []validation.FieldError{{Field: "items[0].serviceId", Message: "doesn't match any of the project's services"}}},
			http.StatusBadRequest, []string{"items[0].serviceId"}},
		{"no such project", services.ErrProjectNotFound, http.StatusNotFound, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			store.err = c.err
			rec := do(t, h, http.MethodPut, path, body)
			p := decodeProblem(t, rec)
			if rec.Code != c.wantStatus || !slices.Equal(fieldNames(p), c.wantFields) {
				t.Errorf("status %d with fields %v, want %d with %v (body %s)", rec.Code, fieldNames(p), c.wantStatus, c.wantFields, rec.Body.String())
			}
		})
	}
}

func TestVariables(t *testing.T) {
	// A service's, and the project's own, which are read and set the same way
	for of, path := range map[string]string{"service": "/api/v1/services/%s/variables", "project": "/api/v1/projects/%s/variables"} {
		t.Run(of, func(t *testing.T) {
			store := &fakeServices{list: []services.Service{testService},
				vars: map[string]string{"TOKEN": "t0k3n", "MODE": "live", "URL": "${{db.URL}}?${{TOKEN}}&${{db.URL}}"}}
			h := handler(Stores{Services: store})
			known, unknown := fmt.Sprintf(path, testService.ID), fmt.Sprintf(path, uuid.New())
			if of == "project" {
				known = fmt.Sprintf(path, testProject.ID)
			}

			read := func(rec *httptest.ResponseRecorder) []Variable {
				var list VariableList
				if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
					t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
				}
				return list.Items
			}
			rec := do(t, h, http.MethodGet, known, "")
			items := read(rec)
			if len(items) != 3 || items[0].Key != "MODE" || slices.ContainsFunc(items, func(v Variable) bool { return v.Value != nil }) {
				t.Fatalf("listed %+v, want names only, by name", items)
			}
			// What one refers to is no secret, as its value may be
			if refs := items[2].References; items[0].References != nil || refs == nil || !slices.Equal(*refs, []string{"db.URL", "TOKEN"}) {
				t.Errorf("listed as referring to %v and %v", items[0].References, refs)
			}
			rec = do(t, h, http.MethodPost, known+"/reveal", "")
			if items := read(rec); len(items) != 3 || *items[1].Value != "t0k3n" {
				t.Errorf("revealed %+v", items)
			}
			// A variable sent without a value keeps the one it has
			rec = do(t, h, http.MethodPut, known, `{"items":[{"key":"TOKEN"},{"key":"MODE","value":"test"}]}`)
			if got := store.setVars; rec.Code != http.StatusOK || len(got) != 2 || got[0].Value != nil || *got[1].Value != "test" {
				t.Errorf("set: status %d, store got %+v", rec.Code, got)
			}
			if items := read(rec); items[0].Value != nil {
				t.Errorf("setting them gave back values: %+v", items)
			}
			if rec := do(t, h, http.MethodGet, unknown, ""); rec.Code != http.StatusNotFound {
				t.Errorf("of an unknown one: status %d", rec.Code)
			}
			for err, want := range map[error]int{services.ErrDeleting: http.StatusConflict,
				&validation.Error{Fields: []validation.FieldError{{Field: "variables.MODE", Message: "refers to itself"}}}: http.StatusBadRequest} {
				store.err = err
				if rec := do(t, h, http.MethodPut, known, `{"items":[]}`); rec.Code != want {
					t.Errorf("%v: status %d, want %d", err, rec.Code, want)
				}
			}
		})
	}
}

func TestDeployProject(t *testing.T) {
	path := "/api/v1/projects/" + testProject.ID.String() + "/deploys"
	store := &fakeServices{releases: []services.Release{testRelease}}
	h := handler(Stores{Services: store})

	rec := do(t, h, http.MethodPost, path, `{}`)
	var list ReleaseList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusAccepted || err != nil || len(list.Items) != 1 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	// Absent, it's every service with changes; empty, none
	if store.only != nil {
		t.Errorf("no list gave the store %v, want nil", store.only)
	}
	if do(t, h, http.MethodPost, path, `{"serviceIds":[]}`); store.only == nil || len(store.only) != 0 {
		t.Errorf("an empty list gave the store %v, want empty", store.only)
	}
	for err, want := range map[error]int{
		services.ErrProjectNotFound: http.StatusNotFound,
		services.ErrNotFound:        http.StatusNotFound,
		services.ErrDeleting:        http.StatusConflict,
		services.ErrNoImage:         http.StatusConflict,
		scope.ErrUpgrading:          http.StatusConflict,
		scope.ErrRollingBack:        http.StatusConflict,
		scope.ErrDeploying:          http.StatusConflict,
	} {
		store.err = err
		if rec := do(t, h, http.MethodPost, path, `{"serviceIds":["`+uuid.NewString()+`"]}`); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestDiscardChanges(t *testing.T) {
	path := "/api/v1/projects/" + testProject.ID.String() + "/discards"
	changed := testService
	changed.Changes = []services.StagedChange{{What: "image", Kind: services.Changed}, {What: services.ChangedVariable, Name: "MODE", Kind: services.Added}}
	store := &fakeServices{list: []services.Service{changed}}
	h := handler(Stores{Services: store})

	rec := do(t, h, http.MethodPost, path, `{}`)
	var list ServiceList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusOK || err != nil || len(list.Items) != 1 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if got := list.Items[0].Changes; len(got) != 2 || got[0].ID != "image" || got[0].Name != nil || got[1].ID != "variable.MODE" || *got[1].Name != "MODE" ||
		got[1].What != StagedVariable || got[1].Kind != StagedAdded {
		t.Errorf("changes %+v", got)
	}
	// Absent, it's all of every service's, or all of one's; empty, none
	if store.discarded != nil {
		t.Errorf("no list gave the store %v, want nil", store.discarded)
	}
	id := testServiceID.String()
	do(t, h, http.MethodPost, path, `{"services":[{"serviceId":"`+id+`"},{"serviceId":"`+id+`","changes":[]},{"serviceId":"`+id+`","changes":["image"]}]}`)
	if d := store.discarded; len(d) != 3 || d[0].Service != testServiceID || d[0].Changes != nil || d[1].Changes == nil || !slices.Equal(d[2].Changes, []string{"image"}) {
		t.Errorf("the store got %+v", d)
	}
	for err, want := range map[error]int{
		services.ErrProjectNotFound: http.StatusNotFound,
		services.ErrNotFound:        http.StatusNotFound,
		services.ErrDeleting:        http.StatusConflict,
		&services.TiedError{}:       http.StatusConflict,
	} {
		store.err = err
		if rec := do(t, h, http.MethodPost, path, `{}`); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

// The contract names every setting that can change, and everything else that does
func TestStagedChangesAreInTheContract(t *testing.T) {
	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	known := spec.Components.Schemas["StagedChange"].Value.Properties["what"].Value.Enum
	want := []string{services.ChangedService, services.ChangedLogin, services.ChangedVariable, services.ChangedKey, services.ChangedVolume, services.ChangedNode}
	for name := range spec.Components.Schemas["ServiceSettings"].Value.Properties {
		if name != "mounts" {
			want = append(want, name)
		}
	}
	for _, name := range want {
		if !slices.Contains(known, any(name)) {
			t.Errorf("a changed %s isn't in the contract", name)
		}
	}
	if len(known) != len(want) {
		t.Errorf("the contract has %v, want %v", known, want)
	}
}

func TestCreateRelease(t *testing.T) {
	other := services.Release{ID: uuid.New(), ServiceID: uuid.New(), Number: 1}
	store := &fakeServices{list: []services.Service{testService}, releases: []services.Release{testRelease, other}}
	h := handler(Stores{Services: store})
	path := "/api/v1/services/" + testService.ID.String() + "/releases"

	rec := do(t, h, http.MethodPost, path, `{}`)
	if rec.Code != http.StatusAccepted || !slices.Equal(store.deployed, []uuid.UUID{testService.ID}) {
		t.Errorf("deploy: status %d, store deployed %v", rec.Code, store.deployed)
	}
	rec = do(t, h, http.MethodPost, path, `{"redeployOf":"`+testRelease.ID.String()+`"}`)
	var r Release
	if err := json.Unmarshal(rec.Body.Bytes(), &r); rec.Code != http.StatusAccepted || err != nil || store.redeployed != testRelease.ID ||
		r.RedeployOf == nil || *r.RedeployOf != 2 {
		t.Errorf("redeploy: status %d, body %s", rec.Code, rec.Body.String())
	}
	// Another service's release isn't this one's to deploy again
	store.redeployed = uuid.Nil
	rec = do(t, h, http.MethodPost, path, `{"redeployOf":"`+other.ID.String()+`"}`)
	if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || !slices.Equal(fieldNames(p), []string{"redeployOf"}) || store.redeployed != uuid.Nil {
		t.Errorf("another service's release: status %d, body %s", rec.Code, rec.Body.String())
	}
	store.err = services.ErrDeleting
	if rec := do(t, h, http.MethodPost, path, `{}`); rec.Code != http.StatusConflict {
		t.Errorf("deploying one being deleted: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/releases/"+testRelease.ID.String(), ""); rec.Code != http.StatusOK {
		t.Errorf("get a release: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/releases/"+uuid.NewString(), ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown release: status %d", rec.Code)
	}
}

func TestInspectImage(t *testing.T) {
	clusterID := uuid.New()
	health := map[uuid.UUID]metrics.Health{
		uuid.New(): {Kubernetes: &metrics.KubernetesNode{Architecture: "arm64"}},
		uuid.New(): {Kubernetes: &metrics.KubernetesNode{Architecture: "arm64"}},
		uuid.New(): {Kubernetes: &metrics.KubernetesNode{Architecture: "amd64"}},
		uuid.New(): {},
	}
	reader := &fakeImages{image: images.Image{Repository: "docker.io/library/nginx", Tag: "1.29", Digest: "sha256:abc", User: "101"}}
	svc := services.Service{ID: uuid.New()}
	h := handler(Stores{Services: &fakeServices{list: []services.Service{svc}}, Images: reader, Clusters: &fakeClusters{list: []clusters.Cluster{{ID: clusterID}}}, Metrics: &fakeMetrics{nodesHealth: health}})

	rec := do(t, h, http.MethodPost, "/api/v1/images/inspect",
		`{"image":"nginx:1.29","clusterId":"`+clusterID.String()+`","login":{"username":"ada","password":"s3cret"}}`)
	var img ImageDetails
	if err := json.Unmarshal(rec.Body.Bytes(), &img); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	// The build read is for most of the cluster's nodes, and lists come as lists, never null
	if reader.arch != "arm64" || reader.login.Username != "ada" || img.Root || img.Ports == nil || img.Platforms == nil || img.Volumes == nil {
		t.Errorf("read for %q, gave %+v", reader.arch, img)
	}
	if do(t, h, http.MethodPost, "/api/v1/images/inspect", `{"image":"nginx:1.29"}`); reader.arch != "" || reader.login != nil {
		t.Errorf("with no cluster, read for %q with %v", reader.arch, reader.login)
	}
	// With none given, the login the service has saved is used
	for body, want := range map[string]string{`{"image":"acme/api:2","serviceId":"` + svc.ID.String() + `"}`: "saved",
		`{"image":"acme/api:2","serviceId":"` + svc.ID.String() + `","login":{"username":"ada","password":"s3cret"}}`: "ada"} {
		if do(t, h, http.MethodPost, "/api/v1/images/inspect", body); reader.login == nil || reader.login.Username != want {
			t.Errorf("for a service, read with %v, want %s", reader.login, want)
		}
	}
	rec = do(t, h, http.MethodPost, "/api/v1/images/inspect", `{"image":"nginx:1.29","serviceId":"`+uuid.NewString()+`"}`)
	if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || !slices.Equal(fieldNames(p), []string{"serviceId"}) {
		t.Errorf("an unknown service: status %d, body %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, http.MethodPost, "/api/v1/images/inspect", `{"image":"nginx:1.29","clusterId":"`+uuid.NewString()+`"}`)
	if p := decodeProblem(t, rec); rec.Code != http.StatusBadRequest || !slices.Equal(fieldNames(p), []string{"clusterId"}) {
		t.Errorf("an unknown cluster: status %d, body %s", rec.Code, rec.Body.String())
	}

	reader.err = &images.Error{Kind: images.Unauthorized, Reason: "The registry refused the login."}
	rec = do(t, h, http.MethodPost, "/api/v1/images/inspect", `{"image":"ghcr.io/acme/api:2"}`)
	var refused ImageProblem
	if err := json.Unmarshal(rec.Body.Bytes(), &refused); rec.Code != http.StatusUnprocessableEntity || err != nil ||
		refused.Kind != ImageProblemKindUnauthorized || refused.Detail != "The registry refused the login." {
		t.Errorf("a refused login: status %d, body %s", rec.Code, rec.Body.String())
	}
}
