package database_test

import (
	"database/sql"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/velrod-dev/velrod/apps/server/internal/database"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
)

var migrationName = regexp.MustCompile(`^\d{5}_[a-z0-9_]+\.sql$`)

func TestMigrationsAreNumberedInSequence(t *testing.T) {
	// Building the migrator only reads the embedded files; this database is never contacted
	db, err := sql.Open("pgx", "postgres://localhost:1/unused")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m, err := database.NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range m.ListSources() {
		if !migrationName.MatchString(s.Path) {
			t.Errorf("%s: name must look like 00001_description.sql", s.Path)
		}
		if want := int64(i + 1); s.Version != want {
			t.Errorf("%s: version %d, want %d (no gaps or duplicates)", s.Path, s.Version, want)
		}
	}
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestMigrationsApplyAndRollBack(t *testing.T) {
	db := stdlib.OpenDBFromPool(databasetest.New(t))
	t.Cleanup(func() { _ = db.Close() })
	m, err := database.NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	// Every Down section must run cleanly, and the schema must then rebuild from scratch
	if _, err := m.DownTo(ctx, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if version, err := m.GetDBVersion(ctx); err != nil || version != 0 {
		t.Fatalf("version after rolling back everything = %d (err %v), want 0", version, err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if pending, err := m.HasPending(ctx); err != nil || pending {
		t.Fatalf("pending after up = %v (err %v), want false", pending, err)
	}
}

// A service that was live before domains came leads them to its first port, without another deploy.
func TestDomainsKnowTheirPortFromBefore(t *testing.T) {
	pool := databasetest.New(t)
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })
	m, err := database.NewMigrator(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := m.UpTo(ctx, 44); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH c AS (INSERT INTO clusters (name, kubernetes_version, container_runtime, cni, pod_network_cidr, service_cidr, dns_domain)
				VALUES ('Lab', '1.37', 'containerd', 'flannel', '10.244.0.0/16', '10.96.0.0/12', 'cluster.local') RETURNING id),
			n AS (INSERT INTO nodes (cluster_id, role, name, address, ssh_port, ssh_user) SELECT id, 'control-plane', 'cp-1', '192.0.2.1', 22, 'root' FROM c),
			p AS (INSERT INTO projects (name) VALUES ('Shop') RETURNING id),
			e AS (INSERT INTO environments (project_id, name, cluster_id, namespace) SELECT p.id, 'production', c.id, 'shop-production' FROM p, c RETURNING id),
			s AS (INSERT INTO services (project_id, name, hostname) SELECT p.id, n, n FROM p, unnest(ARRAY['web', 'worker', 'draft']) n RETURNING id, name),
			st AS (INSERT INTO service_settings (service_id, environment_id, settings) SELECT s.id, e.id, '{"ports": [{"number": 1}]}' FROM s, e)
		INSERT INTO releases (service_id, environment_id, number, status, settings)
			SELECT s.id, e.id, 1, 'live', CASE s.name WHEN 'web' THEN '{"ports": [{"number": 3000}, {"number": 9001}]}'::jsonb ELSE '{"ports": []}' END FROM s, e WHERE s.name <> 'draft'`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpTo(ctx, 45); err != nil {
		t.Fatal(err)
	}
	var web, worker, draft *int
	if err := pool.QueryRow(ctx, `SELECT max(main_port) FILTER (WHERE name = 'web'), max(main_port) FILTER (WHERE name = 'worker'), max(main_port) FILTER (WHERE name = 'draft')
		FROM service_settings JOIN services ON id = service_id`).Scan(&web, &worker, &draft); err != nil {
		t.Fatal(err)
	}
	if web == nil || *web != 3000 || worker != nil || draft != nil {
		t.Errorf("web %v, worker %v, draft %v", web, worker, draft)
	}
}
