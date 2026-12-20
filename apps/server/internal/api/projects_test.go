package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

type fakeProjects struct {
	list    []projects.Project
	created projects.New
	changed projects.Change
	visited uuid.UUID
	err     error
}

func (f *fakeProjects) Create(_ context.Context, n projects.New) (projects.Project, error) {
	f.created = n
	if f.err != nil {
		return projects.Project{}, f.err
	}
	return projects.Project{ID: uuid.New(), Name: n.Name, Environment: projects.Environment{Namespace: n.Namespace}}, nil
}

func (f *fakeProjects) List(context.Context) ([]projects.Project, error) { return f.list, f.err }

func (f *fakeProjects) Get(_ context.Context, id uuid.UUID) (projects.Project, error) {
	for _, p := range f.list {
		if p.ID == id {
			return p, nil
		}
	}
	return projects.Project{}, projects.ErrNotFound
}

func (f *fakeProjects) Update(ctx context.Context, id uuid.UUID, c projects.Change) (projects.Project, error) {
	f.changed = c
	if f.err != nil {
		return projects.Project{}, f.err
	}
	return f.Get(ctx, id)
}

func (f *fakeProjects) Visit(ctx context.Context, id uuid.UUID) error {
	f.visited = id
	_, err := f.Get(ctx, id)
	return err
}

func (f *fakeProjects) Delete(ctx context.Context, id uuid.UUID) (projects.Project, error) {
	p, err := f.Get(ctx, id)
	p.Deleting = true
	return p, err
}

var testProject = projects.Project{
	ID: uuid.MustParse("01a294e5-e3bc-7e21-a325-412d8105d661"), Name: "Acme Store", Description: "The shop",
	CreatedBy: actor.Actor{Name: "Ada"}, CreatedAt: time.Date(2026, 12, 20, 19, 20, 23, 0, time.UTC),
	Environment: projects.Environment{ID: uuid.MustParse("01a294e5-e3bd-75b4-898b-89e9c23170a2"), Name: "production",
		ClusterID: uuid.MustParse("01a294da-1041-79d0-91d0-a9d37d90ac1d"), ClusterName: "Lab", Namespace: "acme-store-production"},
}

func TestListAndGetProjects(t *testing.T) {
	h := handler(Stores{Projects: &fakeProjects{list: []projects.Project{testProject}}})
	rec := do(t, h, http.MethodGet, "/api/v1/projects", "")
	var list ProjectList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusOK || err != nil || len(list.Items) != 1 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	got := list.Items[0]
	if got.Name != "Acme Store" || *got.CreatedBy != "Ada" || got.Environment.Namespace != "acme-store-production" ||
		got.Environment.ClusterName != "Lab" || got.Problem != nil || got.VisitedAt != nil {
		t.Errorf("listed %+v", got)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/projects/"+uuid.NewString(), ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown project: status %d", rec.Code)
	}
}

func TestCreateProject(t *testing.T) {
	store := &fakeProjects{}
	rec := do(t, handler(Stores{Projects: store}), http.MethodPost, "/api/v1/projects",
		`{"name":"Acme Store","clusterId":"01a294da-1041-79d0-91d0-a9d37d90ac1d"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	// The store fills in the namespace and description it's left without
	if store.created.Namespace != "" || store.created.Description != "" || store.created.Name != "Acme Store" {
		t.Errorf("store got %+v", store.created)
	}

	for _, c := range []struct {
		name       string
		err        error
		wantStatus int
		wantFields []string
	}{
		{"invalid", &validation.Error{Fields: []validation.FieldError{{Field: "namespace", Message: "is one Kubernetes keeps for itself"}}},
			http.StatusBadRequest, []string{"namespace"}},
		{"a name taken", projects.ErrNameTaken, http.StatusConflict, []string{"name"}},
		{"a namespace taken in Velrod", projects.ErrNamespaceTaken, http.StatusConflict, []string{"namespace"}},
		{"a namespace taken on the cluster", projects.ErrNamespaceExists, http.StatusConflict, []string{"namespace"}},
		{"no such cluster", projects.ErrClusterNotFound, http.StatusBadRequest, []string{"clusterId"}},
		{"a cluster not set up", projects.ErrClusterNotReady, http.StatusUnprocessableEntity, []string{"clusterId"}},
		{"the cluster refused", &projects.ClusterError{Reason: "Velrod couldn't log in to cp-1."}, http.StatusUnprocessableEntity, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Projects: &fakeProjects{err: c.err}}), http.MethodPost, "/api/v1/projects",
				`{"name":"Acme Store","clusterId":"01a294da-1041-79d0-91d0-a9d37d90ac1d"}`)
			p := decodeProblem(t, rec)
			if rec.Code != c.wantStatus || !slices.Equal(fieldNames(p), c.wantFields) {
				t.Errorf("status %d with fields %v, want %d with %v (body %s)", rec.Code, fieldNames(p), c.wantStatus, c.wantFields, rec.Body.String())
			}
			if clusterErr, ok := errors.AsType[*projects.ClusterError](c.err); ok && *p.Detail != clusterErr.Reason {
				t.Errorf("detail %q, want the cluster's reason", *p.Detail)
			}
		})
	}
}

func TestChangeProjects(t *testing.T) {
	store := &fakeProjects{list: []projects.Project{testProject}}
	h := handler(Stores{Projects: store})
	path := "/api/v1/projects/" + testProject.ID.String()

	if rec := do(t, h, http.MethodPatch, path, `{"description":"Its new line"}`); rec.Code != http.StatusOK ||
		store.changed.Name != nil || *store.changed.Description != "Its new line" {
		t.Errorf("update: status %d, store got %+v", rec.Code, store.changed)
	}
	store.err = projects.ErrDeleting
	if rec := do(t, h, http.MethodPatch, path, `{"name":"Late"}`); rec.Code != http.StatusConflict {
		t.Errorf("updating one being deleted: status %d", rec.Code)
	}
	store.err = nil

	rec := do(t, h, http.MethodDelete, path, "")
	var deleting Project
	if err := json.Unmarshal(rec.Body.Bytes(), &deleting); rec.Code != http.StatusAccepted || err != nil || !deleting.Deleting {
		t.Errorf("delete: status %d, body %s", rec.Code, rec.Body.String())
	}

	if rec := do(t, h, http.MethodPost, path+"/visits", ""); rec.Code != http.StatusNoContent || store.visited != testProject.ID {
		t.Errorf("visit: status %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/projects/"+uuid.NewString()+"/visits", ""); rec.Code != http.StatusNotFound {
		t.Errorf("visiting no project: status %d", rec.Code)
	}
}
