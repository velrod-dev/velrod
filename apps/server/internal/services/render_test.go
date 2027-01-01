package services

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"sigs.k8s.io/yaml"

	"github.com/velrod-dev/velrod/apps/server/internal/certificates"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/templates"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// manifest is the objects as one manifest, in the order they're applied.
func manifest(t *testing.T, o objects) string {
	t.Helper()
	var all []any
	for _, s := range o.secrets {
		all = append(all, s)
	}
	if o.job != nil {
		all = append(all, o.job)
	}
	for _, s := range o.services {
		all = append(all, s)
	}
	for _, p := range o.policies {
		all = append(all, p)
	}
	all = append(all, o.workload)
	for _, b := range o.budgets {
		all = append(all, b)
	}
	docs := make([]string, len(all))
	for i, obj := range all {
		doc, err := yaml.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		docs[i] = string(doc)
	}
	return strings.Join(docs, "---\n")
}

func TestRender(t *testing.T) {
	bucket := templates.ServiceOf("bucket", "bucket")
	base := target{
		project:     uuid.MustParse("01a294e5-e3bc-7e21-a325-412d8105d661"),
		environment: uuid.MustParse("01a294e5-e3bd-75b4-898b-89e9c23170a2"),
		service:     uuid.MustParse("01a29500-0000-7000-8000-000000000001"),
		namespace:   "acme-store-production",
	}
	for name, c := range map[string]struct {
		target func(target) target
		spec   spec
	}{
		// A worker of nothing but an image, as root, on a cluster that can't give it a user namespace
		"minimal": {
			target: func(t target) target { t.hostname = "worker"; return t },
			spec: spec{number: 1, image: "docker.io/library/busybox:1.37@sha256:" + strings.Repeat("a", 64),
				settings: Settings{Image: "busybox:1.37", CPU: 100, Memory: 64, Replicas: 1, Ports: []Port{}}},
		},
		// A web service: a non-root user by number, an HTTP check, variables, two replicas and a pre-deploy command, in
		// user namespaces
		"web": {
			target: func(t target) target { t.hostname = "api"; t.userNamespaces = true; return t },
			spec: spec{number: 13, image: "ghcr.io/acme/api:1.29@sha256:" + strings.Repeat("b", 64), user: "1000:1000",
				variables: map[string]string{"DATABASE_URL": "postgres://db:5432/shop", "LOG_LEVEL": "info"},
				settings: Settings{Image: "ghcr.io/acme/api:1.29", Ports: []Port{{Number: 8080}}, Health: "/healthz", CPU: 250, Memory: 512, Replicas: 2,
					PreDeploy: `npm run migrate -- --lock "$(hostname).$$"`, Start: `node server.js --level "$LOG_LEVEL" --prefix '$x'`}},
		},
		// Open on every node, from a private registry, as a named user, on the architectures its image is built for
		"open": {
			target: func(t target) target {
				t.hostname = "game"
				t.userNamespaces = true
				t.archs = []string{"amd64"}
				return t
			},
			spec: spec{number: 2, image: "registry.example.com/acme/game:2@sha256:" + strings.Repeat("c", 64), user: "app",
				login:    &images.Login{Username: "ada", Password: "token"},
				settings: Settings{Image: "registry.example.com/acme/game:2", Ports: []Port{{Number: 7777, OnNodes: true}, {Number: 9100}}, CPU: 500, Memory: 1024, Replicas: 1}},
		},
		// One with data, as a user that isn't root, and a pre-deploy command, which gets none of it
		"volume": {
			target: func(t target) target {
				t.hostname = "files"
				t.userNamespaces = true
				t.volumes = map[uuid.UUID]volumes.Volume{uuid.MustParse("01a29500-0000-7000-8000-00000000000a"): {Claim: "files-0000000a"}}
				return t
			},
			spec: spec{number: 4, image: "docker.io/acme/files:4@sha256:" + strings.Repeat("d", 64), user: "1001",
				settings: Settings{Image: "acme/files:4", Ports: []Port{{Number: 8080}}, CPU: 250, Memory: 512, Replicas: 1, PreDeploy: "true",
					Mounts: []volumes.Mount{{Volume: uuid.MustParse("01a29500-0000-7000-8000-00000000000a"), Path: "/data"}}}},
		},
		// A database from a template, with its certificate, its shared memory and a folder of its volume
		"database": {
			target: func(t target) target {
				t.hostname = "postgres"
				t.userNamespaces = true
				t.volumes = map[uuid.UUID]volumes.Volume{uuid.MustParse("01a29500-0000-7000-8000-00000000000b"): {Claim: "postgres-0000000b"}}
				t.avoids = []string{"old-1.lan"}
				t.certificate = &certificates.Certificate{Authority: []byte("ca\n"), Certificate: []byte("cert\n"), Key: []byte("key\n")}
				return t
			},
			spec: spec{number: 1, image: "ghcr.io/velrod-dev/postgres:18@sha256:" + strings.Repeat("e", 64),
				settings: Settings{Image: "ghcr.io/velrod-dev/postgres:18", Ports: []Port{{Number: 5432}}, CPU: 250, Memory: 512, Replicas: 1, Start: "postgres -c ssl=on",
					Mounts: []volumes.Mount{{Volume: uuid.MustParse("01a29500-0000-7000-8000-00000000000b"), Path: "/var/lib/postgresql"}},
					Origin: &Origin{Template: "postgres", Service: "postgres", Series: "18",
						Runtime: templates.Runtime{Certificate: true, Group: 999, SharedMemory: 128, Folder: "data"}}}},
		},
		// Of an image that would run as root, as its template has it
		"bucket": {
			target: func(t target) target {
				t.hostname = "uploads"
				t.volumes = map[uuid.UUID]volumes.Volume{uuid.MustParse("01a29500-0000-7000-8000-00000000000c"): {Claim: "uploads-0000000c"}}
				return t
			},
			spec: spec{number: 1, image: "docker.io/dxflrs/garage:v2.6.0@sha256:" + strings.Repeat("f", 64),
				variables: map[string]string{"BUCKET": "uploads", "ENDPOINT": "http://uploads:3900", "REGION": "auto",
					"ACCESS_KEY_ID": "GK0123456789abcdef01234567", "SECRET_ACCESS_KEY": strings.Repeat("cd", 32)},
				settings: Settings{Image: "dxflrs/garage:v2.6.0", Ports: []Port{{Number: 3900}}, CPU: 250, Memory: 256, Replicas: 1, Start: bucket.Start,
					Mounts: []volumes.Mount{{Volume: uuid.MustParse("01a29500-0000-7000-8000-00000000000c"), Path: bucket.Volume}},
					Origin: &Origin{Template: "bucket", Service: "bucket", Series: "2", Runtime: bucket.Runtime}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := manifest(t, render(c.target(base), c.spec))
			golden := "testdata/render-" + name + ".yaml"
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("the manifest differs from %s; run go test -update if that's meant:\n%s", golden, got)
			}
		})
	}
}

// New content is a new Secret, and the same content the same one
func TestSecretsAreNamedByTheirContent(t *testing.T) {
	tg := target{hostname: "api", namespace: "shop"}
	one := render(tg, spec{image: "nginx:1", settings: Settings{Replicas: 1}, variables: map[string]string{"A": "1"}}).secrets[0]
	same := render(tg, spec{image: "nginx:1", settings: Settings{Replicas: 1}, variables: map[string]string{"A": "1"}}).secrets[0]
	other := render(tg, spec{image: "nginx:1", settings: Settings{Replicas: 1}, variables: map[string]string{"A": "2"}}).secrets[0]
	if *one.Name != *same.Name || *one.Name == *other.Name || !strings.HasPrefix(*one.Name, "api-env-") {
		t.Errorf("names %s, %s, %s", *one.Name, *same.Name, *other.Name)
	}
}

// A pre-deploy Job's name fits a label value, whatever the hostname's length
func TestPreDeployName(t *testing.T) {
	service := uuid.MustParse("01a29500-0000-7000-8000-0000deadbeef")
	for hostname, want := range map[string]string{
		"web":                                    "web-v3-pre-deploy",
		strings.Repeat("a", 49):                  strings.Repeat("a", 49) + "-v3-pre-deploy",
		strings.Repeat("a", 56):                  strings.Repeat("a", 40) + "-deadbeef-v3-pre-deploy",
		strings.Repeat("a", 39) + "-bcdefghijkl": strings.Repeat("a", 39) + "-deadbeef-v3-pre-deploy",
	} {
		if got := preDeployName(target{hostname: hostname, service: service}, 3); got != want || len(got) > 63 {
			t.Errorf("preDeployName(%q) = %q, want %q", hostname, got, want)
		}
	}
}

// Nothing of one service has the name of another's, whatever they're called
func TestNamesNeverOverlap(t *testing.T) {
	settings := Settings{Image: "nginx:1", Ports: []Port{{Number: 80, OnNodes: true}}, Replicas: 2, PreDeploy: "true"}
	seen := map[string]string{}
	for _, name := range []string{"API", "API nodes", "api--nodes", "API v1 pre-deploy", strings.Repeat("a", 60), strings.Repeat("a", 55) + " b"} {
		o := render(target{hostname: HostnameFor(name), namespace: "shop", service: uuid.New()}, spec{number: 1, image: "nginx:1", settings: settings})
		names := []string{"Deployment/" + *o.workload.(deployment).Name, "Job/" + *o.job.Name}
		for _, s := range o.services {
			names = append(names, "Service/"+*s.Name)
		}
		for _, p := range o.policies {
			names = append(names, "NetworkPolicy/"+*p.Name)
		}
		for _, n := range names {
			if other, ok := seen[n]; ok && HostnameFor(other) != HostnameFor(name) {
				t.Errorf("%q and %q both have %s", other, name, n)
			}
			seen[n] = name
			if _, object, _ := strings.Cut(n, "/"); len(object) > 63 {
				t.Errorf("%s is %d characters", n, len(object))
			}
		}
	}
}

func TestPortsDuring(t *testing.T) {
	got := portsDuring([]Port{{Number: 8080}, {Number: 9100}}, []Port{{Number: 80, OnNodes: true}, {Number: 9100, OnNodes: true}})
	if want := []Port{{Number: 8080}, {Number: 9100, OnNodes: true}, {Number: 80, OnNodes: true}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestHostnameFor(t *testing.T) {
	for name, want := range map[string]string{
		"Web":                   "web",
		"Postgres DB":           "postgres-db",
		"Shared":                "service-shared",
		"2FA":                   "service-2fa",
		"日本":                    "service",
		strings.Repeat("a", 70): strings.Repeat("a", 52),
	} {
		if got := HostnameFor(name); got != want {
			t.Errorf("HostnameFor(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestTagOf(t *testing.T) {
	for ref, want := range map[string]string{
		"docker.io/library/nginx:1.29@sha256:abc": "1.29",
		"registry.example.com:5000/acme/api":      "",
		"registry.example.com:5000/acme/api:2":    "2",
		"ghcr.io/acme/api@sha256:abc":             "",
	} {
		if got := tagOf(ref); got != want {
			t.Errorf("tagOf(%q) = %q, want %q", ref, got, want)
		}
	}
}
