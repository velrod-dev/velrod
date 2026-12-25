package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

type fakeCertificates struct {
	certificates setup.ClusterCertificates
	first        map[uuid.UUID]time.Time
	// err is what Get returns, and refused what Renew does
	err, refused error
	renewed      []uuid.UUID
}

func (f *fakeCertificates) Get(context.Context, uuid.UUID) (setup.ClusterCertificates, error) {
	return f.certificates, f.err
}

func (f *fakeCertificates) FirstExpiry(context.Context, []uuid.UUID) (map[uuid.UUID]time.Time, error) {
	return f.first, f.err
}

func (f *fakeCertificates) Renew(_ context.Context, id uuid.UUID) error {
	f.renewed = append(f.renewed, id)
	return f.refused
}

func TestGetCertificates(t *testing.T) {
	path := "/api/v1/clusters/" + uuid.NewString() + "/certificates"
	certs := &fakeCertificates{}
	has := func(name string, want ...string) {
		t.Helper()
		rec := do(t, handler(Stores{Certificates: certs}), http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		for _, w := range want {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("%s: body lacks %s: %s", name, w, rec.Body.String())
			}
		}
	}
	has("not read yet", `{"authorities":[],"certificates":[]}`)
	day := time.Date(2027, 12, 7, 17, 46, 56, 0, time.UTC)
	certs.certificates = setup.ClusterCertificates{ReadAt: day.AddDate(-1, 0, 0), Problem: "Velrod couldn't log in.", CertificateReading: setup.CertificateReading{
		Certificates: []setup.Certificate{{Name: "apiserver", ExpiresAt: day}, {Name: "etcd-server", ExpiresAt: day, External: true}},
		Authorities:  []setup.Certificate{{Name: "ca", ExpiresAt: day.AddDate(9, 0, 0)}}},
		Run: &setup.Run{ID: uuid.New(), Status: setup.RunRunning}}
	has("read", `{"expiresAt":"2027-12-07T17:46:56Z","external":false,"name":"apiserver"}`, `"external":true,"name":"etcd-server"`, `"name":"ca"`,
		`"readAt":"2026-12-07T17:46:56Z"`, `"problem":"Velrod couldn't log in."`, `"status":"running"`)
	certs.err = setup.ErrClusterNotFound
	if rec := do(t, handler(Stores{Certificates: certs}), http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown cluster: %d", rec.Code)
	}
}

func TestRenewCertificates(t *testing.T) {
	id := uuid.New()
	path := "/api/v1/clusters/" + id.String() + "/certificates/renewals"
	certs := &fakeCertificates{certificates: setup.ClusterCertificates{Run: &setup.Run{Status: setup.RunQueued}}}
	if rec := do(t, handler(Stores{Certificates: certs}), http.MethodPost, path, ""); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"status":"queued"`) ||
		len(certs.renewed) != 1 || certs.renewed[0] != id {
		t.Errorf("%d %s, renewed %v", rec.Code, rec.Body.String(), certs.renewed)
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		title  string
	}{
		{"an unknown cluster", setup.ErrClusterNotFound, http.StatusNotFound, "Cluster not found"},
		{"one that isn't set up", setup.ErrClusterNotSetUp, http.StatusConflict, "Not set up"},
		{"keys kept elsewhere", setup.ErrNoneRenewable, http.StatusConflict, "Can't renew them"},
		{"a node joining", scope.ErrSettingUp, http.StatusConflict, "Setting up"},
		{"nodes being checked", scope.ErrChecking, http.StatusConflict, "Checking"},
		{"a renewal under way", scope.ErrRenewing, http.StatusConflict, "Renewing certificates"},
		{"an upgrade under way", scope.ErrUpgrading, http.StatusConflict, "Upgrading"},
		{"a deploy under way", scope.ErrDeploying, http.StatusConflict, "Deploying"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, handler(Stores{Certificates: &fakeCertificates{refused: tc.err}}), http.MethodPost, path, "")
			if rec.Code != tc.status || decodeProblem(t, rec).Title != tc.title {
				t.Errorf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
