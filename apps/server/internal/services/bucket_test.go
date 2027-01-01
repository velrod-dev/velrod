package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/velrod-dev/velrod/apps/server/internal/garage"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
)

// server is a Garage server that takes keys, and never one it once deleted again.
type server struct {
	keys, deleted []string
	err           error
	// told runs once, after it's read and before what it said is stored
	told func()
}

func (s *server) run(_ context.Context, command []string, input []byte) ([]byte, []byte, error) {
	if s.err != nil {
		return nil, nil, s.err
	}
	var asked struct{ ID string }
	_ = json.Unmarshal(input, &asked)
	if command[2] == "DeleteKey" {
		s.keys, s.deleted = without(s.keys, asked.ID), append(s.deleted, asked.ID)
		return []byte("null"), nil, nil
	}
	keys := []map[string]string{}
	for _, id := range s.keys {
		keys = append(keys, map[string]string{"accessKeyId": id})
	}
	if told := s.told; told != nil {
		s.told = nil
		told()
	}
	out, err := json.Marshal(map[string]any{"objects": 3, "bytes": 2048, "keys": keys})
	return out, nil, err
}

// start has it take the key as it starts, which it does of every release that starts.
func (s *server) start(t *testing.T, id string) {
	t.Helper()
	if slices.Contains(s.deleted, id) {
		t.Fatalf("garage wouldn't start with %s, which was revoked", id)
	}
	if !slices.Contains(s.keys, id) {
		s.keys = append(s.keys, id)
	}
}

func makeBucket(t *testing.T, store *Store, project uuid.UUID, name string) Service {
	t.Helper()
	list, err := store.CreateFrom(t.Context(), project, FromTemplate{Template: "bucket", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return list[0]
}

func TestBucket(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	b := makeBucket(t, store, shop, "Uploads")
	if !b.Staged || b.VariablesProblem != "" || len(b.Settings.Mounts) != 1 || b.Settings.Bucket() == nil || b.Settings.Database() != nil || b.Bucket != nil {
		t.Errorf("made %+v", b)
	}
	c, err := store.BucketConnection(ctx, b.ID)
	if err != nil || c.Bucket != "uploads" || c.Endpoint != "http://uploads:3900" || c.Region != "auto" || len(c.KeyID) != 26 || len(c.Secret) != 64 || c.PublicEndpoint != "" {
		t.Errorf("connection %+v, %v", c, err)
	}
	for _, name := range []string{"ab", "My S3alias"} {
		if _, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "bucket", Name: name}); !slices.Equal(fieldsOf(t, err), []string{"name"}) {
			t.Errorf("a bucket named %s: %v", name, err)
		}
	}

	// How it's reached is its template's, and only over a domain from outside
	value := "x"
	if _, err := store.AddVariables(ctx, b.ID, []Variable{{"A", &value}}); !errors.Is(err, ErrBucketVariables) {
		t.Errorf("added a variable: %v", err)
	}
	if _, err := store.SetVariables(ctx, b.ID, nil); !errors.Is(err, ErrBucketVariables) {
		t.Errorf("took its variables: %v", err)
	}
	open := b.Settings
	open.Ports = []Port{{Number: 3900, OnNodes: true}}
	if _, err := store.Update(ctx, b.ID, Change{Settings: &open}); !slices.Equal(fieldsOf(t, err), []string{"settings.ports[0].number"}) {
		t.Errorf("opened on nodes: %v", err)
	}

	web := createWeb(t, store, shop)
	public := "${{uploads.PUBLIC_ENDPOINT}}"
	if _, err := store.AddVariables(ctx, web, []Variable{{"PUBLIC", &public}}); !slices.Equal(fieldsOf(t, err), []string{"variables.PUBLIC"}) {
		t.Errorf("a public endpoint with no domain: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO domains (service_id, environment_id, hostname, certificate) VALUES ($1, $2, 'files.example.com', 'public')`, b.ID, b.Environment.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddVariables(ctx, web, []Variable{{"PUBLIC", &public}}); err != nil {
		t.Errorf("a public endpoint: %v", err)
	}
	if c, err := store.BucketConnection(ctx, b.ID); err != nil || c.PublicEndpoint != "https://files.example.com" {
		t.Errorf("connection with a domain %+v, %v", c, err)
	}
	own := "${{web.PUBLIC_ENDPOINT}}"
	if _, err := store.AddVariables(ctx, web, []Variable{{"OWN", &own}}); err == nil {
		t.Error("a service that isn't a bucket has a public endpoint")
	}
	if _, err := store.BucketConnection(ctx, web); !errors.Is(err, ErrNotBucket) {
		t.Errorf("a web service's connection: %v", err)
	}
	if _, err := store.RotateKey(ctx, web); !errors.Is(err, ErrNotBucket) {
		t.Errorf("a web service's new key: %v", err)
	}
}

// A new key reaches what refers to it with a deploy, while the old works until it's revoked, after which nothing brings it back
func TestBucketKeys(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	b := makeBucket(t, store, shop, "Uploads")
	web := createWeb(t, store, shop)
	id := "${{uploads.ACCESS_KEY_ID}}"
	if _, err := store.AddVariables(ctx, web, []Variable{{"AWS_ACCESS_KEY_ID", &id}}); err != nil {
		t.Fatal(err)
	}
	g := &server{}
	d := NewDeployer(store, setUp{}, nil, connected{fake.NewClientset()}, nil, nil, nil)
	d.inReplica = func(*kube.Conn, Service) garage.Run { return g.run }

	get := func(id uuid.UUID) Service {
		t.Helper()
		svc, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	key := func() string {
		t.Helper()
		c, err := store.BucketConnection(ctx, b.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c.KeyID
	}
	look := func() {
		t.Helper()
		if err := (&BucketsWorker{deployer: d}).Work(ctx, &river.Job[LookAtBucketsArgs]{}); err != nil {
			t.Fatal(err)
		}
	}
	// Runs a release, as its deploy does, failing once it's started with reason
	run := func(r Release, reason string) {
		t.Helper()
		if _, err := store.begin(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
		if r.ServiceID == b.ID {
			kept, err := store.releaseSecrets(ctx, pool, []uuid.UUID{r.ID})
			if err != nil {
				t.Fatal(err)
			}
			g.start(t, kept[r.ID].variables["ACCESS_KEY_ID"])
		}
		var o outcome
		if reason != "" {
			o.err = &failure{reason}
		}
		if err := store.finish(ctx, r.ID, o); err != nil {
			t.Fatal(err)
		}
		look()
	}
	deploy := func(id uuid.UUID, reason string) Release {
		t.Helper()
		list, err := store.Deploy(ctx, []uuid.UUID{id})
		if err != nil {
			t.Fatal(err)
		}
		run(list[0], reason)
		return list[0]
	}
	rotate := func() {
		t.Helper()
		if svc, err := store.RotateKey(ctx, b.ID); err != nil || !svc.Staged || !slices.Equal(svc.Changes, []StagedChange{{What: ChangedKey, Kind: Changed}}) {
			t.Fatalf("rotated to %+v, %v", svc.Changes, err)
		}
	}

	if _, err := d.RevokeOldKeys(ctx, b.ID); !errors.Is(err, ErrNotDeployed) {
		t.Errorf("revoked before a deploy: %v", err)
	}
	v1 := deploy(b.ID, "")
	deploy(web, "")
	first := key()
	if u := get(b.ID).Bucket; u == nil || u.Objects != 3 || u.Bytes != 2048 || len(u.OldKeys) != 0 {
		t.Errorf("read %+v", u)
	}

	rotate()
	if !get(web).Staged {
		t.Error("what refers to the key isn't staged")
	}
	if key() != first {
		t.Error("the connection is the draft's, not what runs")
	}
	deploy(b.ID, "")
	second := key()
	if u := get(b.ID).Bucket; !slices.Equal(u.OldKeys, []string{first}) || !slices.Equal(u.OldKeyUsers, []uuid.UUID{web}) {
		t.Errorf("after rotating, read %+v", u)
	}
	deploy(web, "")
	if u := get(b.ID).Bucket; len(u.OldKeys) != 1 || len(u.OldKeyUsers) != 0 {
		t.Errorf("after the web service followed, read %+v", u)
	}

	// One whose deploy failed is the draft's still, so it's not revoked
	rotate()
	deploy(b.ID, "It didn't start.")
	if key() != second || len(g.keys) != 3 {
		t.Fatalf("runs with %s of %v", key(), g.keys)
	}
	// Even while it's being read, which then doesn't bring back what was there before
	var svc Service
	var err error
	g.told = func() { svc, err = d.RevokeOldKeys(ctx, b.ID) }
	look()
	if u := get(b.ID).Bucket; len(u.OldKeys) != 0 {
		t.Errorf("a read from before they were revoked brought back %v", u.OldKeys)
	}
	if err != nil || len(svc.Bucket.OldKeys) != 0 || !slices.Equal(g.deleted, []string{first}) {
		t.Fatalf("revoked %v, left %+v, %v", g.deleted, svc.Bucket, err)
	}
	deploy(b.ID, "")
	third := key()

	// An earlier release gets the key the bucket has now
	r, err := store.Redeploy(ctx, v1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u := get(b.ID).Bucket; len(u.OldKeys) != 0 {
		t.Errorf("old keys while it deploys: %v", u.OldKeys)
	}
	if _, err := d.RevokeOldKeys(ctx, b.ID); !errors.Is(err, ErrDeploying) {
		t.Errorf("revoked during a deploy: %v", err)
	}
	run(r, "")
	if key() != third || get(b.ID).Staged {
		t.Errorf("an earlier release runs with %s, staged: %+v", key(), get(b.ID).Changes)
	}

	rotate()
	if _, err := store.Discard(ctx, shop, []Discard{{Service: b.ID, Changes: []string{ChangedKey}}}); err != nil {
		t.Fatal(err)
	}
	if svc := get(b.ID); svc.Staged {
		t.Errorf("after discarding a new key: %+v", svc.Changes)
	}

	events, err := store.Events(ctx, b.ID, 20)
	if err != nil || !slices.ContainsFunc(events, func(e Event) bool { return e.Kind == EventKeysRevoked && e.Message == "Revoked 1 old key." }) {
		t.Errorf("events %+v, %v", events, err)
	}
	g.err = fmt.Errorf("gone")
	if _, err := d.RevokeOldKeys(ctx, b.ID); err == nil {
		t.Error("revoked with no server there")
	}
	if _, err := d.RevokeOldKeys(ctx, web); !errors.Is(err, ErrNotBucket) {
		t.Errorf("revoked a web service's: %v", err)
	}
}

// Buckets are read side by side, so one that doesn't answer holds up none of the others, and each has its own users
func TestSeveralBuckets(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop, blog := project(t, pool, "shop"), project(t, pool, "blog")
	buckets := []Service{makeBucket(t, store, shop, "One"), makeBucket(t, store, shop, "Two"), makeBucket(t, store, blog, "One")}
	d := NewDeployer(store, setUp{}, nil, connected{fake.NewClientset()}, nil, nil, nil)
	// Each answers once all are asked on its cluster, with an old key of its own that one service of each project runs with
	var asked sync.WaitGroup
	asked.Add(2)
	d.inReplica = func(_ *kube.Conn, svc Service) garage.Run {
		return func(ctx context.Context, _ []string, _ []byte) ([]byte, []byte, error) {
			if svc.ProjectID == shop {
				asked.Done()
				all := make(chan struct{})
				go func() { asked.Wait(); close(all) }()
				select {
				case <-all:
				case <-time.After(10 * time.Second):
					return nil, nil, errors.New("asked one after another")
				}
			}
			return []byte(`{"objects":1,"bytes":1,"keys":[{"accessKeyId":"GK` + svc.Name + `"}]}`), nil, nil
		}
	}
	users := map[uuid.UUID]uuid.UUID{}
	for _, at := range []uuid.UUID{shop, blog} {
		web, old := createWeb(t, store, at), "GKOne"
		if _, err := store.AddVariables(ctx, web, []Variable{{"KEY", &old}}); err != nil {
			t.Fatal(err)
		}
		users[at] = web
		list, err := store.DeployProject(ctx, at, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if _, err := store.begin(ctx, r.ID); err != nil {
				t.Fatal(err)
			}
			if err := store.finish(ctx, r.ID, outcome{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := (&BucketsWorker{deployer: d}).Work(ctx, &river.Job[LookAtBucketsArgs]{}); err != nil {
		t.Fatal(err)
	}
	all, err := store.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range buckets {
		i := slices.IndexFunc(all, func(svc Service) bool { return svc.ID == b.ID })
		var want []uuid.UUID
		if b.Name == "One" {
			want = []uuid.UUID{users[b.ProjectID]}
		}
		if u := all[i].Bucket; u == nil || !slices.Equal(u.OldKeys, []string{"GK" + b.Name}) || !slices.Equal(u.OldKeyUsers, want) {
			t.Errorf("%s of %s: read %+v, want its key used by %v", b.Name, b.ProjectID, u, want)
		}
	}
}
