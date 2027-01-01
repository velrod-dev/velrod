package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

func TestListTemplates(t *testing.T) {
	rec := do(t, handler(Stores{}), http.MethodGet, "/api/v1/templates?category=databases", "")
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"id":"postgres"`) || !strings.Contains(body, `"versions":["18","19","17"]`) {
		t.Errorf("status %d, body %s", rec.Code, body)
	}
}

func TestCreateFromTemplate(t *testing.T) {
	store := &fakeServices{}
	h := handler(Stores{Services: store})
	path, node := "/api/v1/projects/"+testProject.ID.String()+"/templates", uuid.New()
	rec := do(t, h, http.MethodPost, path, `{"template":"postgres","version":"17","name":"Orders","volume":{"nodeId":"`+node.String()+`"}}`)
	if f := store.from; rec.Code != http.StatusCreated || f.Template != "postgres" || f.Series != "17" || f.Name != "Orders" || f.Volume.Node == nil || *f.Volume.Node != node {
		t.Errorf("status %d, store got %+v", rec.Code, f)
	}
	for err, want := range map[error]int{services.ErrTemplateNotFound: http.StatusBadRequest, services.ErrProjectNotFound: http.StatusNotFound,
		services.ErrNameTaken: http.StatusConflict, services.ErrDeleting: http.StatusConflict,
		&validation.Error{Fields: []validation.FieldError{{Field: "version", Message: "isn't one"}}}: http.StatusBadRequest} {
		store.err = err
		if rec := do(t, h, http.MethodPost, path, `{"template":"postgres"}`); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestRevealConnection(t *testing.T) {
	store := &fakeServices{connection: services.Connection{Host: "postgres", Port: 5432, User: "postgres", Password: "secret", URL: "postgresql://x"}}
	h := handler(Stores{Services: store})
	path := "/api/v1/services/" + testServiceID.String() + "/connection"
	rec := do(t, h, http.MethodPost, path, "")
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"password":"secret"`) || strings.Contains(body, "outside") {
		t.Errorf("status %d, body %s", rec.Code, body)
	}
	store.connection.Outside = []string{"postgresql://y"}
	if rec := do(t, h, http.MethodPost, path, ""); !strings.Contains(rec.Body.String(), `"outside":["postgresql://y"]`) {
		t.Errorf("open to nodes: body %s", rec.Body.String())
	}
	for err, want := range map[error]int{services.ErrNotFound: http.StatusNotFound, services.ErrNotDatabase: http.StatusConflict} {
		store.err = err
		if rec := do(t, h, http.MethodPost, path, ""); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestAddVariables(t *testing.T) {
	store := &fakeServices{vars: map[string]string{"A": "1", "DATABASE_URL": "x"}}
	h := handler(Stores{Services: store})
	path := "/api/v1/services/" + testServiceID.String() + "/variables"
	rec := do(t, h, http.MethodPatch, path, `{"items":[{"key":"DATABASE_URL","value":"x"}]}`)
	if body := rec.Body.String(); rec.Code != http.StatusOK || len(store.setVars) != 1 || *store.setVars[0].Value != "x" || !strings.Contains(body, `"key":"A"`) || strings.Contains(body, "value") {
		t.Errorf("status %d, body %s, store got %+v", rec.Code, body, store.setVars)
	}
	for err, want := range map[error]int{services.ErrNotFound: http.StatusNotFound, services.ErrDeleting: http.StatusConflict, services.ErrBucketVariables: http.StatusConflict,
		&validation.Error{Fields: []validation.FieldError{{Field: "variables.A", Message: "refers to itself"}}}: http.StatusBadRequest} {
		store.err = err
		for _, method := range []string{http.MethodPatch, http.MethodPut} {
			if rec := do(t, h, method, path, `{"items":[{"key":"A","value":"x"}]}`); rec.Code != want {
				t.Errorf("%s, %v: status %d, want %d", method, err, rec.Code, want)
			}
		}
	}
}
