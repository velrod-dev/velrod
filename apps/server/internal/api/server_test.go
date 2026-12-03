package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/darseen/velrod/apps/server/internal/machines"
	"github.com/darseen/velrod/apps/server/internal/sshkeys"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

type fakeStore struct {
	created   machines.New
	createErr error
	list      []machines.Machine
}

func (f *fakeStore) Create(_ context.Context, n machines.New) (machines.Machine, error) {
	f.created = n
	if f.createErr != nil {
		return machines.Machine{}, f.createErr
	}
	return machines.Machine{ID: uuid.New(), Name: n.Name, Address: n.Address, SSHPort: n.SSHPort, SSHUser: n.SSHUser, CreatedAt: time.Now()}, nil
}

func (f *fakeStore) List(context.Context) ([]machines.Machine, error) { return f.list, nil }

type fakeKeys struct {
	key sshkeys.Key
	err error
}

func (f fakeKeys) Get(context.Context) (sshkeys.Key, error) { return f.key, f.err }

func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) Problem {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
	var p Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v (body %q)", err, rec.Body.String())
	}
	return p
}

func TestHealthz(t *testing.T) {
	// Liveness must not depend on the database
	rec := do(t, NewHandler(fakePinger{err: errors.New("down")}, &fakeStore{}, fakeKeys{}), http.MethodGet, "/healthz", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if body := rec.Body.String(); body != "ok" {
		t.Fatalf("body = %q, want %q", body, "ok")
	}
}

func TestHealthzRejectsOtherMethods(t *testing.T) {
	rec := do(t, NewHandler(fakePinger{}, &fakeStore{}, fakeKeys{}), http.MethodPost, "/healthz", "")

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestReadyz(t *testing.T) {
	tests := []struct {
		name       string
		pingErr    error
		wantStatus int
		wantBody   string
	}{
		{name: "database reachable", wantStatus: http.StatusOK, wantBody: "ok"},
		{name: "database down", pingErr: errors.New("connection refused"), wantStatus: http.StatusServiceUnavailable, wantBody: "database unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, NewHandler(fakePinger{err: tt.pingErr}, &fakeStore{}, fakeKeys{}), http.MethodGet, "/readyz", "")
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if body := rec.Body.String(); body != tt.wantBody {
				t.Fatalf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}

// failingServer fails one operation the way a bug or an outage would.
type failingServer struct{ server }

func (*failingServer) GetLiveness(context.Context, GetLivenessRequestObject) (GetLivenessResponseObject, error) {
	return nil, errors.New("password authentication failed for user velrod")
}

func TestHandlerErrorsDoNotReachClients(t *testing.T) {
	rec := do(t, newHandler(&failingServer{}), http.MethodGet, "/healthz", "")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if body := rec.Body.String(); strings.Contains(body, "password") {
		t.Fatalf("response leaks the internal error: %q", body)
	}
	if p := decodeProblem(t, rec); p.Status != http.StatusInternalServerError {
		t.Fatalf("problem status = %d, want %d", p.Status, http.StatusInternalServerError)
	}
}

func TestListMachines(t *testing.T) {
	// A server in UTC+3 must still answer in UTC
	created := time.Date(2026, 12, 2, 10, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	store := &fakeStore{list: []machines.Machine{
		{ID: uuid.New(), Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root", CreatedAt: created},
		{ID: uuid.New(), Name: "worker-1", Address: "10.0.0.2", SSHPort: 2222, SSHUser: "admin", CreatedAt: created},
	}}
	rec := do(t, NewHandler(fakePinger{}, store, fakeKeys{}), http.MethodGet, "/api/v1/machines", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var got struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0]["name"] != "cp-1" || got.Items[1]["sshPort"] != float64(2222) {
		t.Fatalf("items = %v", got.Items)
	}
	for _, key := range []string{"id", "name", "address", "sshPort", "sshUser", "createdAt"} {
		if _, ok := got.Items[0][key]; !ok {
			t.Errorf("machine is missing %q: %v", key, got.Items[0])
		}
	}
	if got.Items[0]["createdAt"] != "2026-12-02T07:00:00Z" {
		t.Errorf("createdAt = %v, want 2026-12-02T07:00:00Z", got.Items[0]["createdAt"])
	}
}

func TestListMachinesEmptyIsAnArray(t *testing.T) {
	rec := do(t, NewHandler(fakePinger{}, &fakeStore{}, fakeKeys{}), http.MethodGet, "/api/v1/machines", "")

	if body := strings.TrimSpace(rec.Body.String()); body != `{"items":[]}` {
		t.Fatalf("body = %s, want {\"items\":[]}", body)
	}
}

func TestCreateMachineDefaultsThePort(t *testing.T) {
	store := &fakeStore{}
	rec := do(t, NewHandler(fakePinger{}, store, fakeKeys{}), http.MethodPost, "/api/v1/machines",
		`{"name":"cp-1","address":"10.0.0.1","sshUser":"root"}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, http.StatusCreated, rec.Body.String())
	}
	if store.created.SSHPort != 22 {
		t.Fatalf("SSH port = %d, want the default 22", store.created.SSHPort)
	}
	var m Machine
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "cp-1" || m.SSHPort != 22 {
		t.Fatalf("machine = %+v", m)
	}
}

func TestCreateMachineErrors(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		storeErr   error
		wantStatus int
		wantTitle  string
		wantFields []string
	}{
		{
			name:       "invalid fields",
			body:       `{"name":"CP","address":"x","sshUser":"root"}`,
			storeErr:   &machines.ValidationError{Fields: []machines.FieldError{{Field: "name", Message: "bad"}, {Field: "sshPort", Message: "bad"}}},
			wantStatus: http.StatusBadRequest,
			wantTitle:  "Invalid machine",
			wantFields: []string{"name", "sshPort"},
		},
		{
			name:       "name taken",
			body:       `{"name":"cp-1","address":"10.0.0.1","sshUser":"root"}`,
			storeErr:   machines.ErrNameTaken,
			wantStatus: http.StatusConflict,
			wantTitle:  "Machine already exists",
			wantFields: []string{"name"},
		},
		{
			name:       "address taken",
			body:       `{"name":"cp-2","address":"10.0.0.1","sshUser":"root"}`,
			storeErr:   machines.ErrAddressTaken,
			wantStatus: http.StatusConflict,
			wantTitle:  "Machine already exists",
			wantFields: []string{"address"},
		},
		{
			name:       "malformed JSON",
			body:       `{"name":`,
			wantStatus: http.StatusBadRequest,
			wantTitle:  "Malformed request",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, NewHandler(fakePinger{}, &fakeStore{createErr: tt.storeErr}, fakeKeys{}), http.MethodPost, "/api/v1/machines", tt.body)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			p := decodeProblem(t, rec)
			if p.Title != tt.wantTitle || p.Status != tt.wantStatus {
				t.Fatalf("problem = %+v, want title %q status %d", p, tt.wantTitle, tt.wantStatus)
			}
			var fields []string
			if p.Errors != nil {
				for _, f := range *p.Errors {
					fields = append(fields, f.Field)
				}
			}
			if strings.Join(fields, ",") != strings.Join(tt.wantFields, ",") {
				t.Fatalf("field errors = %v, want %v", fields, tt.wantFields)
			}
		})
	}
}

func TestGetSSHKey(t *testing.T) {
	// A server in UTC+3 must still answer in UTC
	created := time.Date(2026, 12, 3, 10, 0, 0, 0, time.FixedZone("UTC+3", 3*60*60))
	keys := fakeKeys{key: sshkeys.Key{
		ID:          uuid.New(),
		PublicKey:   "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKBrp2yHUKy6Vn9eaWq4u9ttP2tv571MkuohmD/B7NFE velrod",
		Fingerprint: "SHA256:Dv8zkQzYvPvEAqAlRo21cTAB9gDw/EiZzMY3Rx53qx4",
		CreatedAt:   created,
	}}
	rec := do(t, NewHandler(fakePinger{}, &fakeStore{}, keys), http.MethodGet, "/api/v1/ssh-key", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, http.StatusOK, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"publicKey":   keys.key.PublicKey,
		"fingerprint": keys.key.Fingerprint,
		"createdAt":   "2026-12-03T07:00:00Z",
	}
	if len(got) != len(want) {
		t.Fatalf("body = %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestGetSSHKeyFailureIsAGenericError(t *testing.T) {
	rec := do(t, NewHandler(fakePinger{}, &fakeStore{}, fakeKeys{err: sshkeys.ErrNoKey}), http.MethodGet, "/api/v1/ssh-key", "")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if p := decodeProblem(t, rec); p.Title != "Internal server error" {
		t.Fatalf("problem = %+v, want the generic internal error", p)
	}
}

func TestServeShutsDownWhenContextIsCancelled(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, ln, NewHandler(fakePinger{}, &fakeStore{}, fakeKeys{})) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the context was cancelled")
	}
}
