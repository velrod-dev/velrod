package certificates

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
)

func TestFor(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	store, ctx, now := NewStore(pool, box), t.Context(), time.Now()
	env, first, second := uuid.New(), uuid.New(), uuid.New()
	cl, err := clusters.NewStore(pool).Create(ctx, clusters.New{
		Name: "shop", KubernetesVersion: "1.37", ContainerRuntime: clusters.RuntimeContainerd, CNI: clusters.CNIFlannel,
		PodNetworkCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/12", DNSDomain: "cluster.local",
		Nodes: []nodes.New{{Role: nodes.RoleControlPlane, Name: "cp-1", Address: "cp.example.com", SSHPort: 22, SSHUser: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, name) VALUES ($1, 'shop')`, env); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO environments (id, project_id, name, cluster_id, namespace) VALUES ($1, $1, 'production', $2, 'shop')`, env, cl.ID); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]uuid.UUID{"a": first, "b": second} {
		if _, err := pool.Exec(ctx, `INSERT INTO services (id, project_id, name, hostname, canvas_x, canvas_y) VALUES ($1, $2, $3, $3, 0, 0)`, id, env, name); err != nil {
			t.Fatal(err)
		}
	}
	if a, err := store.Authority(ctx, env); err != nil || a != "" {
		t.Errorf("an authority before any deploy: %q, %v", a, err)
	}

	// Two at once share one authority, by which a client checks both
	var wg sync.WaitGroup
	certs := make([]*Certificate, 2)
	for i, id := range []uuid.UUID{first, second} {
		wg.Go(func() {
			var made bool
			var err error
			if certs[i], made, err = store.For(ctx, env, id, []string{"postgres", "10.0.0.1"}, now); err != nil || !made {
				t.Errorf("made %v, %v", made, err)
			}
		})
	}
	wg.Wait()
	authority, err := store.Authority(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(authority))
	for _, c := range certs {
		pair, err := tls.X509KeyPair(c.Certificate, c.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"postgres", "10.0.0.1"} {
			if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
				t.Errorf("as %s: %v", name, err)
			}
		}
	}

	if c := certs[0]; !c.Names("postgres") || !c.Names("10.0.0.1") || c.Names("10.0.0.2") || c.Names("other") {
		t.Error("it says it's for other names than it is")
	}

	// The same one stays for the same names, and a new one comes with others, or in its last year
	if c, made, err := store.For(ctx, env, first, []string{"10.0.0.1", "postgres"}, now); err != nil || made || !bytes.Equal(c.Certificate, certs[0].Certificate) || !bytes.Equal(c.Key, certs[0].Key) {
		t.Errorf("the same names: made %v, %v", made, err)
	}
	if c, err := store.Current(ctx, first); err != nil || c == nil || !bytes.Equal(c.Key, certs[0].Key) {
		t.Errorf("its current one: %v, %v", c, err)
	}
	if _, made, err := store.For(ctx, env, first, []string{"postgres", "10.0.0.2"}, now); err != nil || !made {
		t.Errorf("other names: made %v, %v", made, err)
	}
	if _, made, err := store.For(ctx, env, second, []string{"postgres", "10.0.0.1"}, now.Add(lifetime-renewBefore+time.Hour)); err != nil || !made {
		t.Errorf("in its last year: made %v, %v", made, err)
	}
	if c, err := store.Current(ctx, uuid.New()); err != nil || c != nil {
		t.Errorf("one that has none: %v, %v", c, err)
	}
}
