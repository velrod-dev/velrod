package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
)

func TestFill(t *testing.T) {
	service := func(name string, port int, domain string, vars map[string]string) *source {
		return &source{name: name, hostname: HostnameFor(name), port: port, domain: domain, written: vars}
	}
	l := &lookup{shared: map[string]string{"LEVEL": "info"}, known: map[reference]string{}, services: map[string]*source{
		"postgres": service("Postgres", 5432, "", map[string]string{
			"PASSWORD": "p@ss", "URL": "postgres://app:${{PASSWORD}}@${{VELROD_HOST}}:${{ VELROD_PORT }}/app", "LOST": "${{gone.X}}"}),
		"api": service("API", 0, "api.example.com", nil),
		"loop": service("Loop", 0, "", map[string]string{
			"SELF": "${{SELF}}", "A": "${{loop.B}}", "B": "${{A}}", "OUT": "${{A}}"}),
		"web-app": service("Web app", 80, "", nil),
		"velrod":  service("Velrod", 80, "", map[string]string{"VELROD_HOST": "its own"}),
	}}
	// A release's are values already, whatever they look like
	l.services["filled"] = &source{name: "Filled", hostname: "filled", variables: map[string]string{"RAW": "${{x.Y}}"}}
	l.services["going"] = &source{name: "Going", hostname: "going", deleting: true}

	for value, want := range map[string]string{
		"plain $x $${y} }}":                          "plain $x $${y} }}",
		"${{postgres.URL}}?sslmode=disable":          "postgres://app:p@ss@postgres:5432/app?sslmode=disable",
		"${{ shared.LEVEL }}/${{postgres.PASSWORD}}": "info/p@ss",
		"https://${{VELROD_DOMAIN}}":                 "https://api.example.com",
		"${{velrod.VELROD_HOST}}":                    "its own",
		"${{filled.RAW}}":                            "${{x.Y}}",
	} {
		if got, err := l.fill(value, []reference{{"api", "X"}}); err != nil || got != want {
			t.Errorf("%q = %q, %v, want %q", value, got, err, want)
		}
	}
	for value, want := range map[string]string{
		"${{X}}":                  "refers to itself",
		"${{api.X}}":              "refers to itself",
		"${{NOPE}}":               "refers to NOPE, which API doesn't have",
		"${{postgres.NOPE}}":      "refers to postgres.NOPE, which Postgres doesn't have",
		"${{shared.NOPE}}":        "refers to shared.NOPE, which isn't one of the project's shared variables",
		"${{redis.URL}}":          "refers to redis.URL, but the project has no service at redis",
		"${{going.VELROD_HOST}}":  "refers to going.VELROD_HOST, but the project has no service at going",
		"${{VELROD_PORT}}":        "refers to VELROD_PORT, but API listens on no port",
		"${{loop.VELROD_DOMAIN}}": "refers to loop.VELROD_DOMAIN, but Loop has no domain",
		"${{postgres.LOST}}":      "refers to postgres.LOST, which refers to gone.X, but the project has no service at gone",
		"${{loop.SELF}}":          "refers to loop.SELF, which refers to itself",
		"${{loop.OUT}}":           "refers to loop.OUT, which refers to A, which refers to loop.B, which refers to A, which leads back to it",
		"${{Postgres.URL}}":       "refers to Postgres.URL, but references to Postgres start with its address, postgres",
		"${{Web app.URL}}":        "refers to Web app.URL, but references to Web app start with its address, web-app",
		"${{Nothing.URL}}":        "refers to Nothing.URL, but the project has no service at Nothing",
		"${{.URL}}":               "has a ${{ that doesn't refer to a variable",
		"${{a b}}":                "has a ${{ that doesn't refer to a variable",
		"${{postgres.URL}":        "has a ${{ that doesn't refer to a variable",
		"${{}}":                   "has a ${{ that doesn't refer to a variable",
	} {
		if got, err := l.fill(value, []reference{{"api", "X"}}); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q = %q, %v, want %q", value, got, err, want)
		}
	}
}

// A service from before shared was kept for the project's own variables has them, its own, and no one else's reference
func TestFillForOneCalledShared(t *testing.T) {
	old := &source{name: "Shared", hostname: shared, written: map[string]string{
		"OWN": "mine", "A": "${{OWN}} at ${{VELROD_HOST}}", "LEVEL": "${{shared.LEVEL}}"}}
	web := &source{name: "Web", hostname: "web", written: map[string]string{"X": "${{shared.LEVEL}}"}}
	l := &lookup{shared: map[string]string{"LEVEL": "info"}, known: map[reference]string{}, services: map[string]*source{shared: old, "web": web}}
	want := map[string]string{"OWN": "mine", "A": "mine at shared", "LEVEL": "info"}
	if got, errs := l.variablesOf(old); len(errs) > 0 || !maps.Equal(got, want) {
		t.Errorf("filled in as %v, %v, want %v", got, errs, want)
	}
	if got, want := l.taken(old), map[string]string{"shared.LEVEL": "info"}; !maps.Equal(got, want) {
		t.Errorf("took %v, want %v", got, want)
	}
	if used := l.used(web); len(used) > 0 {
		t.Errorf("web uses %s", used[0].name)
	}
	if _, err := l.fill("${{shared.OWN}}", []reference{{"web", "X"}}); err == nil {
		t.Error("another service got its variable")
	}
}

// Values that double with each step are worked out once each, and end at the most one can have
func TestFillStaysSmall(t *testing.T) {
	for first, tooLong := range map[string]bool{"": false, "x": true} {
		vars := map[string]string{"V0": first}
		for i := range 60 {
			vars[fmt.Sprintf("V%d", i+1)] = strings.Repeat(fmt.Sprintf("${{V%d}}", i), 2)
		}
		api := &source{name: "API", hostname: "api", written: vars}
		l := &lookup{known: map[reference]string{}, services: map[string]*source{"api": api}}
		if _, errs := l.variablesOf(api); (len(errs) > 0) != tooLong {
			t.Errorf("starting with %q: %v", first, errs)
		}
	}
}

// One too long with what it refers to is given up on as it gets so, rather than made first
func TestFillStopsOnceTooLong(t *testing.T) {
	api := &source{name: "API", hostname: "api", written: map[string]string{"X": strings.Repeat("x", maxValue)}}
	l := &lookup{known: map[reference]string{}, services: map[string]*source{"api": api}}
	many := strings.Repeat("${{X}}", maxValue/len("${{X}}"))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := l.fill(many, []reference{{"api", "MANY"}})
	runtime.ReadMemStats(&after)
	if err == nil || !strings.HasPrefix(err.Error(), "has more than 32 KiB") {
		t.Errorf("filled in with %v", err)
	}
	if took := after.TotalAlloc - before.TotalAlloc; took > 16*maxValue {
		t.Errorf("it took %d KiB", took>>10)
	}
}

// Services wait for those they refer to that are on their way, but in no circle
func TestAwaited(t *testing.T) {
	graph := func(uses map[string][]string, idle ...string) *lookup {
		l := &lookup{services: map[string]*source{}}
		for name, hosts := range uses {
			s := &source{name: name, hostname: name, written: map[string]string{}, release: &Release{Status: ReleaseQueued}}
			for _, host := range hosts {
				s.written["OF_"+host] = "${{" + host + ".VELROD_HOST}}"
			}
			if slices.Contains(idle, name) {
				s.release.Status = ReleaseLive
			}
			l.services[name] = s
		}
		return l
	}
	for name, c := range map[string]struct {
		l    *lookup
		want map[string][]string
	}{
		"a chain":           {graph(map[string][]string{"web": {"api"}, "api": {"db"}, "db": nil}), map[string][]string{"web": {"api"}, "api": {"db"}, "db": nil}},
		"one that's live":   {graph(map[string][]string{"api": {"cache", "db"}, "db": nil, "cache": nil}, "db"), map[string][]string{"api": {"cache"}}},
		"one that's gone":   {graph(map[string][]string{"api": {"db"}}), map[string][]string{"api": nil}},
		"two at each other": {graph(map[string][]string{"api": {"web", "db"}, "web": {"api"}, "db": nil}), map[string][]string{"api": {"db"}, "web": nil}},
		"a circle, waited for from outside": {graph(map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"a"}, "web": {"a"}}),
			map[string][]string{"a": nil, "b": nil, "c": nil, "web": {"a"}}},
		"a circle through one that's live": {graph(map[string][]string{"a": {"b"}, "b": {"a"}}, "b"), map[string][]string{"a": nil}},
	} {
		for host, want := range c.want {
			if got := c.l.awaited(c.l.services[host]); !slices.Equal(got, want) {
				t.Errorf("%s: %s waits for %v, want %v", name, host, got, want)
			}
		}
	}
}

// shop is a project with a database and an API that uses it, neither deployed.
type shop struct {
	*Store
	t       *testing.T
	ctx     context.Context
	project uuid.UUID
	db, api Service
}

func newShop(t *testing.T) *shop {
	t.Helper()
	store, pool, ctx := newStore(t)
	s := &shop{Store: store, t: t, ctx: ctx, project: project(t, pool, "shop")}
	s.db = s.add("Postgres", map[string]string{"PASSWORD": "one", "DATABASE_URL": "postgres://app:${{PASSWORD}}@${{VELROD_HOST}}:${{VELROD_PORT}}/app"})
	s.api = s.add("API", map[string]string{"DB": "${{postgres.DATABASE_URL}}", "MODE": "live"})
	return s
}

func (s *shop) add(name string, vars map[string]string) Service {
	s.t.Helper()
	svc, err := s.Create(s.ctx, s.project, New{Name: name, Settings: web("nginx:1.29"), Variables: vars})
	if err != nil {
		s.t.Fatal(err)
	}
	return svc
}

// set makes the service's variables the ones given.
func (s *shop) set(of Service, vars map[string]string) error {
	_, err := s.SetVariables(s.ctx, of.ID, asItems(vars))
	return err
}

func asItems(vars map[string]string) (items []Variable) {
	for k, v := range vars {
		items = append(items, Variable{Key: k, Value: &v})
	}
	return items
}

func (s *shop) queue(of ...Service) []uuid.UUID {
	s.t.Helper()
	var ids []uuid.UUID
	for _, svc := range of {
		ids = append(ids, svc.ID)
	}
	list, err := s.Deploy(s.ctx, ids)
	if err != nil {
		s.t.Fatal(err)
	}
	for i, r := range list {
		ids[i] = r.ID
	}
	return ids
}

// start begins the release, and returns the variables it deploys with.
func (s *shop) start(release uuid.UUID) (*run, map[string]string) {
	s.t.Helper()
	r, err := s.begin(s.ctx, release)
	if err != nil {
		s.t.Fatal(err)
	}
	return r, r.deployed.variables
}

func (s *shop) end(release uuid.UUID, how error) {
	s.t.Helper()
	if err := s.finish(s.ctx, release, outcome{err: how}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shop) staged(of Service, want bool, reason, when string) {
	s.t.Helper()
	got, err := s.Get(s.ctx, of.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	if got.Staged != want || got.StagedReason != reason {
		s.t.Errorf("%s: %s is staged %v, %q, want %v, %q", when, of.Name, got.Staged, got.StagedReason, want, reason)
	}
}

func TestReferencesDeployInOrder(t *testing.T) {
	s := newShop(t)
	if !slices.Equal(s.api.Uses, []uuid.UUID{s.db.ID}) || len(s.db.Uses) != 0 {
		t.Errorf("the API uses %v, and Postgres %v", s.api.Uses, s.db.Uses)
	}
	first := s.queue(s.api, s.db)
	// Whichever job runs first, the API waits for its database
	if _, err := s.begin(s.ctx, first[0]); err == nil || err.Error() != "Postgres must deploy first" {
		t.Fatalf("before Postgres: %v", err)
	}
	if r, _ := s.Release(s.ctx, first[0]); r.Status != ReleaseQueued || r.StartedAt != nil {
		t.Errorf("the one that waits is %s", r.Status)
	}
	s.staged(s.api, false, "", "on its way")
	s.start(first[1])
	if _, err := s.begin(s.ctx, first[0]); err == nil {
		t.Error("it began while Postgres deployed")
	}
	s.end(first[1], nil)
	r, vars := s.start(first[0])
	if want := map[string]string{"DB": "postgres://app:one@postgres:80/app", "MODE": "live"}; !maps.Equal(vars, want) || r.problem != nil || len(r.absent) > 0 {
		t.Errorf("deploys with %v, %v, %v", vars, r.problem, r.absent)
	}
	s.end(first[0], nil)
	s.staged(s.api, false, "", "both live")

	// A new password stages both, and they go out in order
	if err := s.set(s.db, map[string]string{"PASSWORD": "two", "DATABASE_URL": "postgres://${{PASSWORD}}"}); err != nil {
		t.Fatal(err)
	}
	s.staged(s.db, true, "", "a new password")
	s.staged(s.api, true, "What DB takes from Postgres has changed.", "a new password there")
	list, err := s.DeployProject(s.ctx, s.project, nil)
	if err != nil || len(list) != 2 {
		t.Fatalf("deployed %d, %v", len(list), err)
	}
	apis, dbs := list[0], list[1]
	if _, err := s.begin(s.ctx, apis.ID); err == nil {
		t.Error("the API went before Postgres")
	}
	// Postgres fails, and stays as it was: the API gets what that has
	s.start(dbs.ID)
	s.end(dbs.ID, &failure{"It crashed."})
	if _, vars := s.start(apis.ID); vars["DB"] != "postgres://app:one@postgres:80/app" {
		t.Errorf("beside the live Postgres it deploys with %v", vars)
	}
	s.end(apis.ID, nil)
	s.staged(s.api, true, "What DB takes from Postgres has changed.", "with Postgres' changes still to deploy")

	second := s.queue(s.db, s.api)
	s.start(second[0])
	s.end(second[0], nil)
	if _, vars := s.start(second[1]); vars["DB"] != "postgres://two" {
		t.Errorf("after the new password it deploys with %v", vars)
	}
	s.end(second[1], nil)
	s.staged(s.api, false, "", "all live")

	// Going back to its first release has the values of then, and waits for nothing
	s.queue(s.db)
	back, err := s.Redeploy(s.ctx, first[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, vars := s.start(back.ID); vars["DB"] != "postgres://app:one@postgres:80/app" {
		t.Errorf("v1 again deploys with %v", vars)
	}
	s.end(back.ID, nil)
	s.staged(s.api, true, "What DB takes from Postgres has changed.", "an old release live")
}

// Two that refer to each other deploy at once, each with what the other's release has
func TestReferencesInACircle(t *testing.T) {
	s := newShop(t)
	if err := s.set(s.db, map[string]string{"DATABASE_URL": "db", "FOR": "${{api.MODE}}"}); err != nil {
		t.Fatal(err)
	}
	ids := s.queue(s.api, s.db)
	if _, vars := s.start(ids[0]); vars["DB"] != "db" {
		t.Errorf("the API deploys with %v", vars)
	}
	if _, vars := s.start(ids[1]); vars["FOR"] != "live" {
		t.Errorf("Postgres deploys with %v", vars)
	}
	s.end(ids[0], nil)
	s.end(ids[1], nil)
	s.staged(s.api, false, "", "both live")
	s.staged(s.db, false, "", "both live")
}

func TestReferencesAreChecked(t *testing.T) {
	s := newShop(t)
	err := s.set(s.api, map[string]string{"A": "${{redis.URL}}", "B": "${{postgres.NOPE}}", "C": "${{postgres.DATABASE_URL}}", "D": "${{D}}"})
	if !slices.Equal(fields(err), []string{"variables.A", "variables.B", "variables.D"}) {
		t.Errorf("saved: %v", err)
	}
	if vars, _ := s.Variables(s.ctx, s.api.ID); vars["DB"] != "${{postgres.DATABASE_URL}}" {
		t.Errorf("what was refused left %v", vars)
	}
	// In a circle through another service
	if err := s.set(s.db, map[string]string{"DATABASE_URL": "${{api.DB}}"}); !slices.Equal(fields(err), []string{"variables.DATABASE_URL"}) {
		t.Errorf("a circle: %v", err)
	}
	if _, err := s.Create(s.ctx, s.project, New{Name: "Web", Settings: web("nginx:1.29"), Variables: map[string]string{"X": "${{nope.X}}"}}); !slices.Equal(fields(err), []string{"variables.X"}) {
		t.Errorf("a new service: %v", err)
	}
	// Its own port and name are there from the start
	s.add("Web", map[string]string{"AT": "${{VELROD_HOST}}:${{VELROD_PORT}}"})
}

// Of two saves at once that would lead to each other, one is refused, as the second of them is
func TestReferencesSavedAtOnce(t *testing.T) {
	s := newShop(t)
	for i := range 20 {
		for _, svc := range []Service{s.api, s.db} {
			if err := s.set(svc, map[string]string{"X": "plain"}); err != nil {
				t.Fatal(err)
			}
		}
		start, errs := make(chan struct{}), make(chan error)
		for svc, value := range map[*Service]string{&s.api: "${{postgres.X}}", &s.db: "${{api.X}}"} {
			go func() {
				<-start
				errs <- s.set(*svc, map[string]string{"X": value})
			}()
		}
		close(start)
		if a, b := <-errs, <-errs; (a == nil) == (b == nil) {
			t.Fatalf("round %d: %v, %v", i+1, a, b)
		}
	}
}

func TestReferencesToWhatsGone(t *testing.T) {
	s := newShop(t)
	for _, id := range s.queue(s.db, s.api) {
		s.start(id)
		s.end(id, nil)
	}
	if _, err := s.Delete(s.ctx, s.db.ID, false); err != nil {
		t.Fatal(err)
	}
	why := "DB refers to postgres.DATABASE_URL, but the project has no service at postgres."
	got, err := s.Get(s.ctx, s.api.ID)
	if err != nil || got.VariablesProblem != why || got.Staged || len(got.Uses) != 0 {
		t.Errorf("with Postgres going: %q, staged %v, uses %v, %v", got.VariablesProblem, got.Staged, got.Uses, err)
	}
	r, _ := s.start(s.queue(s.api)[0])
	if r.problem == nil || r.problem.reason != why {
		t.Errorf("it deploys with the problem %v", r.problem)
	}
}

// A service can go between the read of it and that of what its project's refer to
func TestAssessOneDeletedSince(t *testing.T) {
	s := newShop(t)
	drafts := []draft{{Service: s.api}}
	if _, err := s.pool.Exec(s.ctx, `DELETE FROM services WHERE id = $1`, s.api.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.assess(s.ctx, s.pool, drafts); err != nil {
		t.Error(err)
	}
}

func TestSharedVariables(t *testing.T) {
	s := newShop(t)
	if vars, err := s.SharedVariables(s.ctx, s.project); err != nil || vars == nil || len(vars) != 0 {
		t.Errorf("at first: %v, %v", vars, err)
	}
	share := func(vars map[string]string) error {
		_, err := s.SetSharedVariables(s.ctx, s.project, asItems(vars))
		return err
	}
	if err := share(map[string]string{"LEVEL": "info", "KEY": "k"}); err != nil {
		t.Fatal(err)
	}
	// One sent without its value keeps it
	if vars, err := s.SetSharedVariables(s.ctx, s.project, []Variable{{Key: "LEVEL"}}); err != nil || !maps.Equal(vars, map[string]string{"LEVEL": "info"}) {
		t.Errorf("KEY left out: %v, %v", vars, err)
	}
	if err := share(map[string]string{"LEVEL": "${{postgres.PASSWORD}}", "1X": "a"}); !slices.Equal(fields(err), []string{"variables.1X", "variables.LEVEL"}) {
		t.Errorf("refused: %v", err)
	}
	if err := s.set(s.api, map[string]string{"LOG": "${{shared.LEVEL}} ${{postgres.PASSWORD}}", "ALSO": "${{LOG}}"}); err != nil {
		t.Fatal(err)
	}
	id := s.queue(s.api)[0]
	if _, vars := s.start(id); vars["LOG"] != "info one" {
		t.Errorf("deploys with %v", vars)
	}
	s.end(id, nil)
	// Of what one variable takes, only what changed is named
	if err := share(map[string]string{"LEVEL": "debug"}); err != nil {
		t.Fatal(err)
	}
	s.staged(s.api, true, "What ALSO and LOG take from the project's shared variables has changed.", "a shared one changed")
	if err := s.set(s.db, map[string]string{"PASSWORD": "two"}); err != nil {
		t.Fatal(err)
	}
	s.staged(s.api, true, "What ALSO and LOG take from Postgres and the project's shared variables has changed.", "both changed")
	if err := share(map[string]string{"LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	s.staged(s.api, true, "What ALSO and LOG take from Postgres has changed.", "the shared one back")
	// An earlier release deployed again still knows what it took
	back, err := s.Redeploy(s.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	s.start(back.ID)
	s.end(back.ID, nil)
	s.staged(s.api, true, "What ALSO and LOG take from Postgres has changed.", "v1 again")

	if _, err := s.SharedVariables(s.ctx, uuid.New()); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("of no project: %v", err)
	}
	if _, err := s.SetSharedVariables(s.ctx, uuid.New(), nil); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("set for no project: %v", err)
	}
	// Another project's are its own
	other := project(t, s.pool, "blog")
	if vars, err := s.SharedVariables(s.ctx, other); err != nil || len(vars) != 0 {
		t.Errorf("another project's: %v, %v", vars, err)
	}
}

// The deploy says what it waits for once, says why it can't fill its variables in, and warns of what isn't there
func TestDeploySaysWhatItRefersTo(t *testing.T) {
	l := newLab(t, web("nginx:1.29"))
	db, err := l.store.Create(l.ctx, l.svc.ProjectID, New{Name: "Postgres", Settings: web("postgres:18"), Variables: map[string]string{"URL": "db"}, Deploy: true})
	if err != nil {
		t.Fatal(err)
	}
	url := "${{postgres.URL}}"
	if _, err := l.store.SetVariables(l.ctx, l.svc.ID, []Variable{{Key: "DB", Value: &url}}); err != nil {
		t.Fatal(err)
	}
	said := func(id uuid.UUID) (lines []string) {
		log, err := l.store.Logs(l.ctx, id, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range log {
			lines = append(lines, line.Message)
		}
		return lines
	}
	v1 := l.change(t, web("nginx:1.29"))
	for range 2 {
		if _, ok := errors.AsType[*river.JobSnoozeError](l.d.deploy(l.ctx, v1)); !ok {
			t.Fatal("it didn't wait for Postgres")
		}
	}
	if got := said(v1); !slices.Equal(got, []string{"Waiting for Postgres to deploy, which its variables refer to."}) {
		t.Errorf("waiting, it said %q", got)
	}
	if err := l.d.deploy(l.ctx, db.Latest.ID); err != nil {
		t.Fatal(err)
	}
	if err := l.d.deploy(l.ctx, v1); err != nil {
		t.Fatal(err)
	}
	l.release(t, v1, ReleaseLive)

	// One that was never deployed is worth a warning
	if _, err := l.store.Create(l.ctx, l.svc.ProjectID, New{Name: "Redis", Settings: web("redis:8")}); err != nil {
		t.Fatal(err)
	}
	host := "${{redis.VELROD_HOST}}"
	if _, err := l.store.SetVariables(l.ctx, l.svc.ID, []Variable{{Key: "DB"}, {Key: "CACHE", Value: &host}}); err != nil {
		t.Fatal(err)
	}
	v2 := l.change(t, web("nginx:1.29"))
	if err := l.d.deploy(l.ctx, v2); err != nil {
		t.Fatal(err)
	}
	if got := said(v2); !slices.Contains(got, "Its variables refer to Redis, which has nothing live, so nothing may answer there.") {
		t.Errorf("with no Redis, it said %q", got)
	}
	l.release(t, v2, ReleaseLive)

	// With Postgres gone, its next release fails before it changes anything
	if _, err := l.pool.Exec(l.ctx, `DELETE FROM services WHERE id = $1`, db.ID); err != nil {
		t.Fatal(err)
	}
	l.c.ClearActions()
	v3 := l.change(t, web("nginx:1.30"))
	if err := l.d.deploy(l.ctx, v3); err != nil {
		t.Fatal(err)
	}
	if r := l.release(t, v3, ReleaseFailed); r.Reason != "DB refers to postgres.URL, but the project has no service at postgres." {
		t.Errorf("v3 failed: %s", r.Reason)
	}
	if acts := l.c.Actions(); len(acts) != 0 {
		t.Errorf("it touched the cluster: %v", acts)
	}
	if svc, err := l.store.Get(l.ctx, l.svc.ID); err != nil || svc.Live == nil || svc.Live.ID != v2 {
		t.Errorf("live is %+v, %v", svc.Live, err)
	}
}
