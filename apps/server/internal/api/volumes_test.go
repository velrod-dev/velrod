package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

type fakeVolumes struct {
	list    []volumes.Volume
	options volumes.Options
	err     error
	size    int
}

func (f *fakeVolumes) List(context.Context) ([]volumes.Volume, error) { return f.list, f.err }

func (f *fakeVolumes) History(_ context.Context, _ uuid.UUID, r volumes.Range, now time.Time) (volumes.History, error) {
	return volumes.History{Range: r, Step: 10 * time.Minute, From: now.Add(-time.Hour), To: now, Readings: []volumes.Reading{{At: now, Used: 4096}}}, f.err
}

func (f *fakeVolumes) Delete(_ context.Context, id uuid.UUID) (volumes.Volume, error) {
	return volumes.Volume{ID: id, Name: "Files data", Deleting: true}, f.err
}

func (f *fakeVolumes) Options(context.Context, clusters.Cluster) (volumes.Options, error) {
	return f.options, f.err
}

func (f *fakeVolumes) Grow(_ context.Context, _ volumes.ClusterGetter, id uuid.UUID, size int) (volumes.Volume, error) {
	f.size = size
	return volumes.Volume{ID: id, Class: "fast", SizeGiB: size}, f.err
}

func TestAddVolume(t *testing.T) {
	store := &fakeServices{list: []services.Service{testService}}
	h := handler(Stores{Services: store})
	path := "/api/v1/services/" + testService.ID.String() + "/volumes"
	node := uuid.New()

	rec := do(t, h, http.MethodPost, path, `{"path":"/data","nodeId":"`+node.String()+`"}`)
	if n := store.volume; rec.Code != http.StatusCreated || n.Path != "/data" || n.Node == nil || *n.Node != node || n.Class != "" {
		t.Errorf("a folder: status %d, store got %+v", rec.Code, n)
	}
	rec = do(t, h, http.MethodPost, path, `{"path":"/data","storageClass":"fast","sizeGiB":10}`)
	if n := store.volume; rec.Code != http.StatusCreated || n.Class != "fast" || n.SizeGiB != 10 || n.Node != nil {
		t.Errorf("a disk: status %d, store got %+v", rec.Code, n)
	}
	volume := uuid.New()
	if rec := do(t, h, http.MethodPut, path+"/"+volume.String(), `{"path":"/srv"}`); rec.Code != http.StatusOK || store.volume.Path != "/srv" || *store.volume.Kept != volume {
		t.Errorf("moved: status %d, store got %+v", rec.Code, store.volume)
	}
	if rec := do(t, h, http.MethodDelete, path+"/"+volume.String(), ""); rec.Code != http.StatusOK {
		t.Errorf("unmounted: status %d", rec.Code)
	}
	store.err = services.ErrVolumeNotFound
	if rec := do(t, h, http.MethodDelete, path+"/"+volume.String(), ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Volume not found") {
		t.Errorf("unmounting one that isn't its: status %d, body %s", rec.Code, rec.Body.String())
	}
	store.err = &validation.Error{Fields: []validation.FieldError{{Field: "path", Message: "must be a folder's full path, such as /data"}}}
	if rec := do(t, h, http.MethodPost, path, `{"path":"data"}`); rec.Code != http.StatusBadRequest || len(fieldNames(decodeProblem(t, rec))) != 1 {
		t.Errorf("a bad path: status %d", rec.Code)
	}
}

func TestMoveVolumes(t *testing.T) {
	store := &fakeServices{list: []services.Service{testService}}
	h := handler(Stores{Services: store})
	path, node := "/api/v1/services/"+testService.ID.String()+"/volume-node", uuid.New()
	rec := do(t, h, http.MethodPut, path, `{"nodeId":"`+node.String()+`"}`)
	if body := rec.Body.String(); rec.Code != http.StatusOK || *store.volume.Node != node || !strings.Contains(body, `"moveTo":"w-2"`) ||
		!strings.Contains(body, `{"id":"node","kind":"changed","name":"w-2","what":"node"}`) {
		t.Errorf("status %d, store got %+v, body %s", rec.Code, store.volume, body)
	}
	for err, want := range map[error]int{services.ErrNotFound: http.StatusNotFound, services.ErrDeleting: http.StatusConflict, volumes.ErrNotOnNode: http.StatusConflict,
		&validation.Error{Fields: []validation.FieldError{{Field: "nodeId", Message: "must be a node of the project's cluster"}}}: http.StatusBadRequest} {
		store.err = err
		if rec := do(t, h, http.MethodPut, path, `{"nodeId":"`+node.String()+`"}`); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

// Settings sent back whole carry what the service mounts, which they leave as it is
func TestSettingsLeaveMounts(t *testing.T) {
	store := &fakeServices{list: []services.Service{testService}}
	rec := do(t, handler(Stores{Services: store}), http.MethodPatch, "/api/v1/services/"+testService.ID.String(),
		`{"settings":{"image":"nginx:1.29","ports":[],"health":"","cpu":250,"memory":512,"replicas":1,"mounts":[{"volumeId":"`+uuid.NewString()+`","path":"/data"}]}}`)
	if rec.Code != http.StatusOK || store.changed.Settings == nil || store.changed.Settings.Mounts != nil {
		t.Errorf("status %d, store got %+v", rec.Code, store.changed.Settings)
	}
}

func TestDeleteVolume(t *testing.T) {
	store := &fakeVolumes{}
	h := handler(Stores{Volumes: store})
	path := "/api/v1/volumes/" + uuid.NewString()
	if rec := do(t, h, http.MethodDelete, path, ""); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"deleting":true`) {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.String())
	}
	for err, want := range map[error]int{volumes.ErrMounted: http.StatusConflict, volumes.ErrNotFound: http.StatusNotFound} {
		store.err = err
		if rec := do(t, h, http.MethodDelete, path, ""); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
	// A service leaves its volumes unless asked not to
	kept := &fakeServices{list: []services.Service{testService}}
	h = handler(Stores{Services: kept})
	for query, with := range map[string]bool{"": false, "?volumes=keep": false, "?volumes=delete": true} {
		if rec := do(t, h, http.MethodDelete, "/api/v1/services/"+testService.ID.String()+query, ""); rec.Code != http.StatusAccepted || kept.withVolumes != with {
			t.Errorf("%q: status %d, volumes too %v", query, rec.Code, kept.withVolumes)
		}
	}
}

func TestVolumeHistory(t *testing.T) {
	store := &fakeVolumes{}
	h := handler(Stores{Volumes: store})
	path := "/api/v1/volumes/" + uuid.NewString() + "/history"
	for query, want := range map[string]string{"": "24h", "?range=7d": "7d"} {
		rec := do(t, h, http.MethodGet, path+query, "")
		if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"range":"`+want+`"`) || !strings.Contains(body, `"step":600`) || !strings.Contains(body, `"usedBytes":4096`) {
			t.Errorf("%q: status %d, body %s", query, rec.Code, body)
		}
	}
	for err, want := range map[error]int{volumes.ErrUnknownRange: http.StatusBadRequest, volumes.ErrNotFound: http.StatusNotFound} {
		store.err = err
		if rec := do(t, h, http.MethodGet, path, ""); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestGrowVolume(t *testing.T) {
	store := &fakeVolumes{}
	h := handler(Stores{VolumeKeeper: store})
	path := "/api/v1/volumes/" + uuid.NewString()
	if rec := do(t, h, http.MethodPatch, path, `{"sizeGiB":20}`); rec.Code != http.StatusOK || store.size != 20 {
		t.Errorf("status %d, to %d GiB", rec.Code, store.size)
	}
	for err, want := range map[error]int{volumes.ErrNoSize: http.StatusConflict, volumes.ErrDeleting: http.StatusConflict, volumes.ErrNotFound: http.StatusNotFound,
		&volumes.Error{Reason: "The cluster didn't make it larger."}: http.StatusUnprocessableEntity} {
		store.err = err
		if rec := do(t, h, http.MethodPatch, path, `{"sizeGiB":20}`); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestVolumeOptions(t *testing.T) {
	store := &fakeVolumes{options: volumes.Options{
		Spots:   []volumes.Spot{{Node: nodes.Node{ID: uuid.New(), Name: "w-1"}, Size: 4 << 30, Free: 1 << 30}, {Node: nodes.Node{ID: uuid.New(), Name: "cp-1"}, Problem: "takes no workloads"}},
		Classes: []volumes.Class{{Name: "fast", Default: true, Grows: true}},
	}}
	h := handler(Stores{Projects: &fakeProjects{list: []projects.Project{testProject}}, Clusters: &fakeClusters{list: []clusters.Cluster{{ID: testProject.Environment.ClusterID, Name: "Lab"}}}, VolumeKeeper: store})
	path := "/api/v1/projects/" + testProject.ID.String() + "/volume-options"
	rec := do(t, h, http.MethodGet, path, "")
	for _, want := range []string{`"freeBytes":1073741824`, `"sizeBytes":4294967296`, `"problem":"takes no workloads"`, `"name":"fast"`, `"grows":true`} {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("status %d, without %s: %s", rec.Code, want, rec.Body.String())
		}
	}
	// A cluster that can't be read says why, and a volume can be added all the same
	store.options, store.err = volumes.Options{}, &volumes.Error{Reason: "Velrod couldn't read the cluster's nodes."}
	if rec := do(t, h, http.MethodGet, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nodes":[],"problem":"Velrod couldn't read the cluster's nodes."`) {
		t.Errorf("out of reach: status %d, body %s", rec.Code, rec.Body.String())
	}
}
