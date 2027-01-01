package services

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/templates"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

func fieldsOf(t *testing.T, err error) (out []string) {
	t.Helper()
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		t.Fatalf("not a validation error: %v", err)
	}
	for _, f := range invalid.Fields {
		out = append(out, f.Field)
	}
	return out
}

// Every database of the catalog can be made, staged, with all its variables filled in
func TestCreateFrom(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	for _, tpl := range templates.List(templates.Databases) {
		list, err := store.CreateFrom(ctx, shop, FromTemplate{Template: tpl.ID})
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: %d services, %v", tpl.ID, len(list), err)
		}
		svc := list[0]
		if !svc.Staged || svc.Latest != nil || svc.VariablesProblem != "" || len(svc.Volumes) != 1 || len(svc.Settings.Mounts) != 1 || svc.Settings.Image != tpl.Versions[0].Image {
			t.Errorf("%s: made %+v", tpl.ID, svc)
		}
		if o := svc.Settings.Origin; svc.Settings.Database() == nil || o.Template != tpl.ID || o.Series != tpl.Versions[0].Series {
			t.Errorf("%s: is from %+v", tpl.ID, o)
		}
		c, err := store.Connection(ctx, svc.ID)
		if err != nil || len(c.Password) != 32 || c.User == "" || !strings.Contains(c.URL, c.User+":"+c.Password+"@"+svc.Hostname+":") || c.Authority != "" || c.Outside != nil {
			t.Errorf("%s: connection %+v, %v", tpl.ID, c, err)
		}
	}

	// A name that's taken gets a number, unless someone asked for it
	list, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "postgres", Series: "17"})
	if err != nil || list[0].Name != "Postgres 2" || list[0].Hostname != "postgres-2" || !strings.HasSuffix(list[0].Settings.Image, ":17") {
		t.Errorf("a second: %+v, %v", list, err)
	}
	if _, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "postgres", Name: "Postgres"}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("a taken name: %v", err)
	}
	if _, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "oracle"}); !errors.Is(err, ErrTemplateNotFound) {
		t.Errorf("an unknown template: %v", err)
	}
	if _, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "postgres", Series: "9"}); !slices.Equal(fieldsOf(t, err), []string{"version"}) {
		t.Errorf("an unknown version: %v", err)
	}
	gone := uuid.New()
	if _, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "postgres", Volume: volumes.New{Node: &gone}}); !slices.Equal(fieldsOf(t, err), []string{"volume.nodeId"}) {
		t.Errorf("a node that's gone: %v", err)
	}
	kept := uuid.New()
	if _, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "postgres", Volume: volumes.New{Kept: &kept}}); !slices.Equal(fieldsOf(t, err), []string{"volume.volumeId"}) {
		t.Errorf("a kept volume: %v", err)
	}
}

// Services made together refer to each other by the hostnames they got, and go in together or not at all
func TestCreateTogether(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	if got, err := renamed("postgresql://x@${{db.VELROD_HOST}}/${{ NAME }}?a=${{shared.B}}", map[string]string{"db": "db-2"}); err != nil || got != "postgresql://x@${{db-2.VELROD_HOST}}/${{NAME}}?a=${{shared.B}}" {
		t.Errorf("renamed to %s, %v", got, err)
	}
	app := New{Name: "App", Settings: web("nginx:1.29"), Variables: map[string]string{"DATABASE": "${{db.VELROD_HOST}}"}}
	both := func(second New) func(*names) ([]New, error) {
		return func(*names) ([]New, error) { return []New{app, second}, nil }
	}
	if _, err := store.create(ctx, shop, both(New{Name: "", Settings: web("nginx:1.29")})); err == nil {
		t.Error("made one of two")
	}
	if list, err := store.List(ctx, shop); err != nil || len(list) != 0 {
		t.Errorf("left %d behind, %v", len(list), err)
	}
	list, err := store.create(ctx, shop, both(New{Name: "DB", Settings: web("nginx:1.29")}))
	if err != nil || len(list) != 2 || !slices.Equal(list[0].Uses, []uuid.UUID{list[1].ID}) || list[0].Position == list[1].Position {
		t.Errorf("made %+v, %v", list, err)
	}
}

// What a template says of a service stays, while its size and what's open of it change
func TestOriginStays(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	list, err := store.CreateFrom(ctx, shop, FromTemplate{Template: "redis"})
	if err != nil {
		t.Fatal(err)
	}
	redis := list[0]
	change := func(with func(*Settings)) error {
		s := redis.Settings
		s.Origin, s.Mounts, s.Ports = nil, nil, slices.Clone(s.Ports)
		with(&s)
		_, err := store.Update(ctx, redis.ID, Change{Settings: &s})
		return err
	}
	if err := change(func(s *Settings) { s.Memory, s.Ports[1].OnNodes = 1024, true }); err != nil {
		t.Errorf("its size and secure port: %v", err)
	}
	if got, err := store.Get(ctx, redis.ID); err != nil || got.Settings.Origin == nil || got.Settings.Memory != 1024 || len(got.Settings.Mounts) != 1 {
		t.Errorf("it's now %+v, %v", got.Settings, err)
	}
	err = change(func(s *Settings) { s.Image, s.Start, s.Ports[0].OnNodes, s.Replicas = "redis:7", "", true, 2 })
	if want := []string{"settings.replicas", "settings.image", "settings.start", "settings.ports[0].number"}; !slices.Equal(fieldsOf(t, err), want) {
		t.Errorf("refused %v, want %v", fieldsOf(t, err), want)
	}
	if err := change(func(s *Settings) { s.Ports = s.Ports[:1] }); !slices.Equal(fieldsOf(t, err), []string{"settings.ports"}) {
		t.Errorf("a port less: %v", err)
	}
	if _, err := store.Unmount(ctx, redis.ID, redis.Volumes[0].ID); !errors.Is(err, ErrTemplateVolume) {
		t.Errorf("unmounted: %v", err)
	}
	if _, err := store.AddVolume(ctx, redis.ID, volumes.New{Path: "/more"}); !errors.Is(err, ErrTemplateVolume) {
		t.Errorf("another volume: %v", err)
	}
	if _, err := store.Connection(ctx, createWeb(t, store, shop)); !errors.Is(err, ErrNotDatabase) {
		t.Errorf("a web service's connection: %v", err)
	}
}

func createWeb(t *testing.T, store *Store, project uuid.UUID) uuid.UUID {
	t.Helper()
	svc, err := store.Create(t.Context(), project, New{Name: "Web", Settings: web("nginx:1.29")})
	if err != nil {
		t.Fatal(err)
	}
	return svc.ID
}

// From its first deploy on, a database has the password it started with, whatever its variables say
func TestFixedVariables(t *testing.T) {
	store, pool, ctx := newStore(t)
	shop := project(t, pool, "shop")
	set := func(svc Service, key string, value *string) error {
		vars, err := store.Variables(ctx, svc.ID)
		if err != nil {
			t.Fatal(err)
		}
		var items []Variable
		for k := range vars {
			if k != key {
				items = append(items, Variable{Key: k})
			}
		}
		if value != nil {
			items = append(items, Variable{Key: key, Value: value})
		}
		_, err = store.SetVariables(ctx, svc.ID, items)
		return err
	}
	make := func(template string) Service {
		list, err := store.CreateFrom(ctx, shop, FromTemplate{Template: template})
		if err != nil {
			t.Fatal(err)
		}
		return list[0]
	}
	pg, redis := make("postgres"), make("redis")
	if err := set(pg, "POSTGRES_PASSWORD", new("mine")); err != nil {
		t.Errorf("before it's deployed: %v", err)
	}
	if err := set(redis, "REDIS_PASSWORD", nil); !slices.Equal(fieldsOf(t, err), []string{"variables.REDIS_PASSWORD"}) {
		t.Errorf("without a password: %v", err)
	}
	// Neither would the database follow, nor its URL have
	for key, value := range map[string]string{"POSTGRES_PASSWORD": "${{shared.PASSWORD}}", "POSTGRES_USER": "a b", "POSTGRES_DB": "app/1", "PGDATA": "${{VELROD_HOST}}"} {
		if err := set(pg, key, &value); !slices.Equal(fieldsOf(t, err), []string{"variables." + key}) {
			t.Errorf("%s as %s: %v", key, value, err)
		}
	}
	if err := set(redis, "REDIS_PASSWORD", new("a/b#c")); !slices.Equal(fieldsOf(t, err), []string{"variables.REDIS_PASSWORD"}) {
		t.Errorf("a password its URL can't have: %v", err)
	}
	// From when it's queued on, as the release has the one from then
	if _, err := store.Deploy(ctx, []uuid.UUID{pg.ID, redis.ID}); err != nil {
		t.Fatal(err)
	}
	if err := set(pg, "POSTGRES_PASSWORD", new("other")); !slices.Equal(fieldsOf(t, err), []string{"variables.POSTGRES_PASSWORD"}) {
		t.Errorf("once it's deployed: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE volumes SET made_at = now()`); err != nil {
		t.Fatal(err)
	}
	if err := set(pg, "MORE", new("x")); err != nil {
		t.Errorf("another variable: %v", err)
	}
	// Its start command gives it the password
	if err := set(redis, "REDIS_PASSWORD", new("other")); err != nil {
		t.Errorf("Redis' password: %v", err)
	}
}

// Once its port is open, it's reached at every node, whatever kind of address that has
func TestConnectionOutside(t *testing.T) {
	store, pool, ctx := newStore(t)
	list, err := store.CreateFrom(ctx, project(t, pool, "shop"), FromTemplate{Template: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	svc := list[0]
	queued, err := store.Deploy(ctx, []uuid.UUID{svc.ID})
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"POSTGRES_USER": "u", "POSTGRES_PASSWORD": "p", "POSTGRES_DB": "app"}
	if _, err := pool.Exec(ctx, `UPDATE releases SET status = 'live', node_ports = '{"5432": 30432}', variables = $2 WHERE id = $1`,
		queued[0].ID, store.sealAs(vars, releaseLabel(queued[0].ID, "variables"))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.certificates.For(ctx, svc.Environment.ID, svc.ID, []string{"db.example.com", "fd00::1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{"db.example.com": "postgresql://u:p@db.example.com:30432/app?sslmode=require", "fd00::1": "postgresql://u:p@[fd00::1]:30432/app?sslmode=require"} {
		if _, err := pool.Exec(ctx, `UPDATE nodes SET address = $1`, address); err != nil {
			t.Fatal(err)
		}
		if c, err := store.Connection(ctx, svc.ID); err != nil || !slices.Equal(c.Outside, []string{want}) {
			t.Errorf("at %s: %v, %v", address, c.Outside, err)
		}
	}
	// One that joined since isn't in its certificate
	if _, err := pool.Exec(ctx, `UPDATE nodes SET address = 'new.example.com'`); err != nil {
		t.Fatal(err)
	}
	if c, err := store.Connection(ctx, svc.ID); err != nil || len(c.Outside) != 0 {
		t.Errorf("at a new node: %v, %v", c.Outside, err)
	}
}

// Setting one variable leaves the others, and is checked like all of them
func TestAddVariables(t *testing.T) {
	store, pool, ctx := newStore(t)
	svc, err := store.Create(ctx, project(t, pool, "shop"), New{Name: "Web", Settings: web("nginx:1.29"), Variables: map[string]string{"A": "1", "B": "2"}})
	if err != nil {
		t.Fatal(err)
	}
	three, four, gone := "3", "4", "${{postgres.X}}"
	if _, err := store.AddVariables(ctx, svc.ID, []Variable{{"B", &three}, {"D", &four}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddVariables(ctx, svc.ID, []Variable{{"D", &three}, {"C", &gone}}); !slices.Equal(fieldsOf(t, err), []string{"variables.C"}) {
		t.Errorf("a reference to nothing: %v", err)
	}
	if got, err := store.Variables(ctx, svc.ID); err != nil || !maps.Equal(got, map[string]string{"A": "1", "B": "3", "D": "4"}) {
		t.Errorf("it has %v, %v", got, err)
	}
}
