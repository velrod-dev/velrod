package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

var testBucket = services.Service{ID: testServiceID, Name: "Uploads", Hostname: "uploads",
	Settings: services.Settings{Origin: &services.Origin{Template: "bucket", Service: "bucket", Series: "2"}}}

func TestRevealBucketConnection(t *testing.T) {
	store := &fakeServices{bucket: services.BucketConnection{Bucket: "uploads", Endpoint: "http://uploads:3900", Region: "auto", KeyID: "GK1", Secret: "secret"}}
	h := handler(Stores{Services: store})
	path := "/api/v1/services/" + testServiceID.String() + "/bucket/connection"
	rec := do(t, h, http.MethodPost, path, "")
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"accessKeyId":"GK1"`) || !strings.Contains(body, `"secretAccessKey":"secret"`) || strings.Contains(body, "publicEndpoint") {
		t.Errorf("status %d, body %s", rec.Code, body)
	}
	store.bucket.PublicEndpoint = "https://files.example.com"
	if rec := do(t, h, http.MethodPost, path, ""); !strings.Contains(rec.Body.String(), `"publicEndpoint":"https://files.example.com"`) {
		t.Errorf("with a domain: body %s", rec.Body.String())
	}
	for err, want := range map[error]int{services.ErrNotFound: http.StatusNotFound, services.ErrNotBucket: http.StatusConflict} {
		store.err = err
		if rec := do(t, h, http.MethodPost, path, ""); rec.Code != want {
			t.Errorf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestRotateAndRevokeBucketKeys(t *testing.T) {
	store, op := &fakeServices{}, &fakeOperator{}
	h := handler(Stores{Services: store, Operator: op})
	path := "/api/v1/services/" + testServiceID.String() + "/bucket/"
	if rec := do(t, h, http.MethodPost, path+"rotate-key", ""); rec.Code != http.StatusOK || store.rotated != testServiceID || !strings.Contains(rec.Body.String(), `"bucket":{"oldKeyUsers":[],"oldKeys":0}`) {
		t.Errorf("rotating: status %d, body %s", rec.Code, rec.Body.String())
	}
	for err, want := range map[error]int{services.ErrNotFound: http.StatusNotFound, services.ErrNotBucket: http.StatusConflict, services.ErrDeleting: http.StatusConflict} {
		store.err = err
		if rec := do(t, h, http.MethodPost, path+"rotate-key", ""); rec.Code != want {
			t.Errorf("rotating, %v: status %d, want %d", err, rec.Code, want)
		}
	}
	revoke := "/api/v1/services/" + testService.ID.String() + "/bucket/revoke-old-keys"
	if rec := do(t, h, http.MethodPost, revoke, ""); rec.Code != http.StatusOK || len(op.done) != 1 {
		t.Errorf("revoking: status %d, body %s", rec.Code, rec.Body.String())
	}
	for err, want := range map[error]int{services.ErrNotBucket: http.StatusConflict, services.ErrDeploying: http.StatusConflict, services.ErrStopped: http.StatusConflict,
		&services.ClusterError{Reason: "Velrod couldn't reach Lab."}: http.StatusUnprocessableEntity} {
		op.err = err
		if rec := do(t, h, http.MethodPost, revoke, ""); rec.Code != want {
			t.Errorf("revoking, %v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestBucketInAService(t *testing.T) {
	svc, user := testBucket, uuid.New()
	svc.Bucket = &services.BucketUsage{Objects: 3, Bytes: 2048, ReadAt: time.Now(), OldKeys: []string{"GK1"}, OldKeyUsers: []uuid.UUID{user}}
	if b := toAPIBucket(svc); b == nil || b.Usage.Objects != 3 || b.OldKeys != 1 || b.OldKeyUsers[0] != user {
		t.Errorf("a bucket is %+v", b)
	}
	if b := toAPIBucket(testService); b != nil {
		t.Errorf("a service that isn't one is %+v", b)
	}
}
