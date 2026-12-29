package services

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// changed are the IDs of the service's changes, each with how it changed.
func changed(svc Service) (out []string) {
	for _, c := range svc.Changes {
		out = append(out, c.ID()+" "+string(c.Kind))
	}
	return out
}

// goLive deploys what the service's draft has.
func (s *shop) goLive(of Service) {
	s.t.Helper()
	release := s.queue(of)[0]
	s.start(release)
	s.end(release, nil)
}

func (s *shop) again(of Service) Service {
	s.t.Helper()
	svc, err := s.Get(s.ctx, of.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	return svc
}

// discard discards the service's changes, all of them with none named.
func (s *shop) discard(of Service, changes ...string) error {
	_, err := s.Discard(s.ctx, s.project, []Discard{{Service: of.ID, Changes: changes}})
	return err
}

func TestDiscardChanges(t *testing.T) {
	s := newShop(t)
	s.goLive(s.db)
	s.goLive(s.api)
	live := s.again(s.api)
	if live.Staged || len(live.Changes) != 0 {
		t.Fatalf("live, it has changes: %v", changed(live))
	}

	next := live.Settings
	next.Image, next.Memory, next.Health = "nginx:1.30", 1024, "/healthz"
	if _, err := s.Update(s.ctx, s.api.ID, Change{Settings: &next, Login: &images.Login{Username: "ada", Password: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.set(s.api, map[string]string{"MODE": "test", "NEW": "1"}); err != nil {
		t.Fatal(err)
	}
	svc := s.again(s.api)
	if want := []string{"image changed", "health changed", "memory changed", "login added", "variable.DB removed", "variable.MODE changed", "variable.NEW added"}; !slices.Equal(changed(svc), want) || !svc.Staged {
		t.Fatalf("changes %v, want %v", changed(svc), want)
	}

	// Some of them, with one that's gone already
	if err := s.discard(s.api, "memory", "login", "variable.DB", "variable.NEW", "variable.OLD"); err != nil {
		t.Fatal(err)
	}
	svc = s.again(s.api)
	if want := []string{"image changed", "health changed", "variable.MODE changed"}; !slices.Equal(changed(svc), want) || svc.Login || svc.Settings.Memory != live.Settings.Memory {
		t.Errorf("after some went: %v, want %v", changed(svc), want)
	}
	// None named is none
	if _, err := s.Discard(s.ctx, s.project, []Discard{{Service: s.api.ID, Changes: []string{}}}); err != nil || len(s.again(s.api).Changes) != 3 {
		t.Errorf("none named: %v, %v", changed(s.again(s.api)), err)
	}
	// Then the rest, of every service
	if err := s.set(s.db, map[string]string{"PASSWORD": "two", "DATABASE_URL": "x"}); err != nil {
		t.Fatal(err)
	}
	list, err := s.Discard(s.ctx, s.project, nil)
	if err != nil || len(list) != 2 || list[0].Staged || list[1].Staged {
		t.Errorf("after all went: %+v, %v", list, err)
	}
	vars, _ := s.Variables(s.ctx, s.api.ID)
	was, _ := s.releaseSecrets(s.ctx, s.pool, []uuid.UUID{live.Live.ID})
	if !maps.Equal(vars, was[live.Live.ID].written) {
		t.Errorf("its variables are %v, want as they were written, %v", vars, was[live.Live.ID].written)
	}

	if _, err := s.Discard(s.ctx, uuid.New(), nil); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("no such project: %v", err)
	}
	if _, err := s.Discard(s.ctx, s.project, []Discard{{Service: uuid.New()}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such service: %v", err)
	}
}

// What an upstream change stages goes back only there, and so isn't one of the service's own
func TestDiscardWhatAnotherChanged(t *testing.T) {
	s := newShop(t)
	s.goLive(s.db)
	s.goLive(s.api)
	if err := s.set(s.db, map[string]string{"PASSWORD": "two", "DATABASE_URL": "postgres://${{PASSWORD}}"}); err != nil {
		t.Fatal(err)
	}
	if err := s.discard(s.api); err != nil {
		t.Fatal(err)
	}
	s.staged(s.api, true, "What DB takes from Postgres has changed.", "after discarding its own")
	if err := s.discard(s.db); err != nil {
		t.Fatal(err)
	}
	s.staged(s.api, false, "", "after discarding Postgres'")
}

// A service that was never deployed is a change itself, which others may refer to
func TestDiscardANewService(t *testing.T) {
	s := newShop(t)
	if got := changed(s.again(s.db)); !slices.Equal(got, []string{"service added"}) {
		t.Fatalf("a new service's changes: %v", got)
	}
	if err := s.discard(s.db, "service"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(s.ctx, s.db.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("it's still there: %v", err)
	}
	if svc := s.again(s.api); svc.VariablesProblem == "" {
		t.Error("the API says nothing of the database that's gone")
	}

	// One whose first release failed was asked for, so only deleting it takes it away
	if err := s.set(s.api, map[string]string{"MODE": "live"}); err != nil {
		t.Fatal(err)
	}
	release := s.queue(s.api)[0]
	s.start(release)
	s.end(release, &failure{"It crashed."})
	if err := s.discard(s.api); err != nil {
		t.Fatal(err)
	}
	s.staged(s.api, true, "No release of it has gone live, so all of it is still to deploy.", "after its first release failed")
}

// What its live variables refer to may be gone, which doesn't keep a draft from going back to them
func TestDiscardBackToWhatsGone(t *testing.T) {
	s := newShop(t)
	s.goLive(s.db)
	s.goLive(s.api)
	if err := s.set(s.api, map[string]string{"MODE": "live"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete(s.ctx, s.db.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := s.discard(s.api); err != nil {
		t.Fatal(err)
	}
	if svc := s.again(s.api); svc.VariablesProblem == "" || len(svc.Changes) != 0 {
		t.Errorf("problem %q, changes %v", svc.VariablesProblem, changed(svc))
	}
	if _, err := s.Discard(s.ctx, s.project, []Discard{{Service: s.db.ID}}); !errors.Is(err, ErrDeleting) {
		t.Errorf("one being deleted: %v", err)
	}
}

// A login is for one registry, so it goes and comes back with the image, and never to another registry
func TestDiscardAMoveToAnotherRegistry(t *testing.T) {
	s := newShop(t)
	settings := web("ghcr.io/acme/api:1")
	svc, err := s.Create(s.ctx, s.project, New{Name: "Private", Settings: settings, Login: &images.Login{Username: "ada", Password: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	s.goLive(svc)
	settings.Image = "quay.io/acme/api:1"
	if svc, err = s.Update(s.ctx, svc.ID, Change{Settings: &settings}); err != nil || svc.Login {
		t.Fatalf("moved: %+v, %v", svc, err)
	}
	if want := []string{"image changed"}; !slices.Equal(changed(svc), want) {
		t.Errorf("changes %v, want %v", changed(svc), want)
	}
	if err := s.discard(svc, "image"); err != nil {
		t.Fatal(err)
	}
	if svc = s.again(svc); !svc.Login || svc.Staged {
		t.Errorf("back: login %v, changes %v", svc.Login, changed(svc))
	}
}

func TestDiscardVolumes(t *testing.T) {
	s := newShop(t)
	settings := web("nginx:1.29")
	settings.Replicas = 2
	svc, err := s.Create(s.ctx, s.project, New{Name: "Files", Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	s.goLive(svc)
	svc, err = s.AddVolume(s.ctx, svc.ID, volumes.New{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	added := svc.Settings.Mounts[0].Volume
	volume := "volume." + added.String()
	if want := []string{"replicas changed", volume + " added"}; !slices.Equal(changed(svc), want) || svc.Changes[1].Name != "Files data" {
		t.Fatalf("changes %+v, want %v", svc.Changes, want)
	}
	// Its two replicas can't come back while the volume stays
	if err := s.discard(svc, "replicas"); err == nil || err.Error() != "Files's replicas can be 1 at most with a volume, which one replica at a time writes to. Discard the change that goes with it too." {
		t.Errorf("two replicas on one volume: %v", err)
	}
	if err := s.discard(svc); err != nil {
		t.Fatal(err)
	}
	if svc = s.again(svc); svc.Staged || len(svc.Volumes) != 0 || svc.Settings.Replicas != 2 {
		t.Errorf("after all went: %+v", svc)
	}

	// Two that changed places go back to them, but not one alone
	for _, path := range []string{"/a", "/b"} {
		if svc, err = s.AddVolume(s.ctx, svc.ID, volumes.New{Path: path}); err != nil {
			t.Fatal(err)
		}
	}
	s.goLive(svc)
	a, b := svc.Settings.Mounts[0].Volume, svc.Settings.Mounts[1].Volume
	for _, m := range []volumes.Mount{{Volume: a, Path: "/c"}, {Volume: b, Path: "/a"}, {Volume: a, Path: "/b"}} {
		if _, err := s.Mount(s.ctx, svc.ID, m.Volume, m.Path); err != nil {
			t.Fatal(err)
		}
	}
	if _, tied := errors.AsType[*TiedError](s.discard(svc, "volume."+a.String())); !tied {
		t.Error("one went back to where the other is")
	}
	if err := s.discard(svc); err != nil || s.again(svc).Staged {
		t.Errorf("both: %v, %v", changed(s.again(svc)), err)
	}

	// One that's taken off is mounted again
	if _, err := s.Unmount(s.ctx, svc.ID, a); err != nil {
		t.Fatal(err)
	}
	if got := changed(s.again(svc)); !slices.Equal(got, []string{"volume." + a.String() + " removed"}) {
		t.Errorf("taken off: %v", got)
	}
	if err := s.discard(svc); err != nil {
		t.Fatal(err)
	}
	if path, on := s.again(svc).Settings.Mounts.Path(a); !on || path != "/a" {
		t.Errorf("it's at %q", path)
	}
}

// A volume the project kept goes back to it with the change, or the new service, that took it
func TestDiscardATakenVolume(t *testing.T) {
	s := newShop(t)
	old, err := s.Create(s.ctx, s.project, New{Name: "Old", Settings: web("nginx:1.29"), Volumes: []volumes.New{{Path: "/data"}}})
	if err != nil {
		t.Fatal(err)
	}
	kept := old.Settings.Mounts[0].Volume
	if _, err := s.pool.Exec(s.ctx, `UPDATE volumes SET made_at = now() WHERE id = $1`, kept); err != nil {
		t.Fatal(err)
	}
	if err := s.forget(s.ctx, old.Environment.ClusterID, old.ID); err != nil {
		t.Fatal(err)
	}
	free := func(when string) {
		t.Helper()
		if v, err := s.volumes.Get(s.ctx, kept); err != nil || v.ServiceID != nil || v.Deleting {
			t.Errorf("%s: %+v, %v", when, v, err)
		}
	}
	taker, err := s.Create(s.ctx, s.project, New{Name: "New", Settings: web("nginx:1.29"), Volumes: []volumes.New{{Path: "/data", Kept: &kept}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.discard(taker); err != nil {
		t.Fatal(err)
	}
	free("after the new service went")
	s.goLive(s.db)
	if _, err := s.AddVolume(s.ctx, s.db.ID, volumes.New{Path: "/data", Kept: &kept}); err != nil {
		t.Fatal(err)
	}
	if err := s.discard(s.db); err != nil {
		t.Fatal(err)
	}
	free("after the change went")
}

// A draft can wait for its image, but nothing deploys without one, and one that had it keeps one
func TestDraftWithoutAnImage(t *testing.T) {
	s := newShop(t)
	if _, err := s.Create(s.ctx, s.project, New{Name: "Later", Settings: web(""), Deploy: true}); !slices.Equal(fields(err), []string{"settings.image"}) {
		t.Errorf("deployed at once: %v", err)
	}
	svc, err := s.Create(s.ctx, s.project, New{Name: "Later", Settings: web("")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(s.ctx, []uuid.UUID{svc.ID}); !errors.Is(err, ErrNoImage) {
		t.Errorf("deployed: %v", err)
	}
	list, err := s.DeployProject(s.ctx, s.project, nil)
	if err != nil || len(list) != 2 || slices.ContainsFunc(list, func(r Release) bool { return r.ServiceID == svc.ID }) {
		t.Errorf("with the rest of the project: %+v, %v", list, err)
	}
	if _, err := s.Update(s.ctx, svc.ID, Change{Settings: new(web(""))}); err != nil {
		t.Errorf("still without one: %v", err)
	}
	if _, err := s.Update(s.ctx, svc.ID, Change{Settings: new(web("nginx:1.29"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(s.ctx, svc.ID, Change{Settings: new(web(""))}); !slices.Equal(fields(err), []string{"settings.image"}) {
		t.Errorf("without the one it had: %v", err)
	}
}
