package sshkeys

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
)

func testBox(t *testing.T, fill byte) *secrets.Box {
	t.Helper()
	b, err := secrets.New(bytes.Repeat([]byte{fill}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestEnsureCreatesTheKeyOnce(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t), testBox(t, 1))
	ctx := t.Context()

	if _, err := store.Get(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Get before Ensure: err = %v, want ErrNoKey", err)
	}

	first, created, err := store.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !created || first.ID.Version() != 7 || first.CreatedAt.IsZero() {
		t.Fatalf("first Ensure = %+v created=%v, want a new key with a UUIDv7 and a creation time", first, created)
	}
	if !strings.HasPrefix(first.PublicKey, "ssh-ed25519 ") || !strings.HasPrefix(first.Fingerprint, "SHA256:") {
		t.Fatalf("key = %+v, want an ssh-ed25519 public key and a SHA256 fingerprint", first)
	}

	again, created, err := store.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created || again != first {
		t.Fatalf("second Ensure = %+v created=%v, want the first key unchanged", again, created)
	}
	got, err := store.Get(ctx)
	if err != nil || got != first {
		t.Fatalf("Get = %+v, %v; want the first key", got, err)
	}
}

func TestEnsureFromManyProcessesAtOnceKeepsOneKey(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	box := testBox(t, 1)
	const n = 8
	keys := make([]Key, n)
	created := make([]bool, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { keys[i], created[i], errs[i] = NewStore(pool, box).Ensure(t.Context()) })
	}
	wg.Wait()

	creators := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("Ensure %d: %v", i, errs[i])
		}
		if keys[i] != keys[0] {
			t.Fatalf("Ensure %d returned %v, want %v like the others", i, keys[i].ID, keys[0].ID)
		}
		if created[i] {
			creators++
		}
	}
	if creators != 1 {
		t.Fatalf("%d calls report creating the key, want exactly 1", creators)
	}
	assertRowCount(t, pool, 1)
}

func TestSignerSignsForThePublicKey(t *testing.T) {
	store := NewStore(databasetest.NewMigrated(t), testBox(t, 1))
	key, _, err := store.Ensure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := store.Signer(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	data := []byte("session data a server asks the client to sign")
	sig, err := signer.Sign(nil, data)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Verify(data, sig); err != nil {
		t.Fatalf("signature doesn't verify against the stored public key: %v", err)
	}
}

func TestPrivateKeyIsStoredEncrypted(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	if _, _, err := NewStore(pool, testBox(t, 1)).Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := pool.QueryRow(t.Context(), `SELECT private_key FROM ssh_keys`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte("OPENSSH PRIVATE KEY")) || bytes.Contains(stored, []byte("openssh-key-v1")) {
		t.Fatal("private key column holds the key in plain text")
	}
}

func TestEnsureFailsWithADifferentEncryptionKey(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	if _, _, err := NewStore(pool, testBox(t, 1)).Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}

	_, _, err := NewStore(pool, testBox(t, 2)).Ensure(t.Context())
	if !errors.Is(err, secrets.ErrDecrypt) || !strings.Contains(err.Error(), secrets.KeyEnv) {
		t.Fatalf("Ensure with another key: err = %v, want ErrDecrypt naming %s", err, secrets.KeyEnv)
	}
	// The existing key must survive; making a new one would lock Velrod out of every node
	assertRowCount(t, pool, 1)
}

func assertRowCount(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM ssh_keys`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Fatalf("ssh_keys has %d rows, want %d", n, want)
	}
}
