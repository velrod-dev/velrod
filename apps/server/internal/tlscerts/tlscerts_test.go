package tlscerts

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
)

func TestGenerateMakesAServerCertificateForEachName(t *testing.T) {
	now := time.Now()
	names := []string{"::1", "127.0.0.1", "localhost", "velrod.home.arpa"}
	cert, err := generate(names, now)
	if err != nil {
		t.Fatal(err)
	}
	leaf := cert.Leaf
	if key, ok := cert.PrivateKey.(*ecdsa.PrivateKey); !ok || key.Curve != elliptic.P256() {
		t.Errorf("private key is %T, want an ECDSA P-256 key", cert.PrivateKey)
	}
	if leaf.IsCA || !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Errorf("IsCA = %v and ExtKeyUsage = %v, want a server certificate that isn't a CA", leaf.IsCA, leaf.ExtKeyUsage)
	}
	if got := leaf.NotAfter.Sub(leaf.NotBefore); got != lifetime || !leaf.NotBefore.Before(now) {
		t.Errorf("valid from %v for %v, want from before %v for %v", leaf.NotBefore, got, now, lifetime)
	}
	if !slices.Equal(leaf.DNSNames, []string{"localhost", "velrod.home.arpa"}) || len(leaf.IPAddresses) != 2 {
		t.Errorf("DNSNames = %v and IPAddresses = %v", leaf.DNSNames, leaf.IPAddresses)
	}
	// A browser that trusts it accepts it at each name
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	for _, name := range names {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots}); err != nil {
			t.Errorf("verify at %s: %v", name, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "elsewhere.example.com", Roots: roots}); err == nil {
		t.Error("verifies at a name it wasn't made for")
	}

	again, err := generate(names, now)
	if err != nil {
		t.Fatal(err)
	}
	if again.Leaf.SerialNumber.Cmp(leaf.SerialNumber) == 0 {
		t.Error("two certificates have the same serial number")
	}
}

func TestCanonicalSortsAndShortensNames(t *testing.T) {
	got := canonical([]string{"velrod.lan", "::ffff:10.0.0.1", "localhost", "0:0:0:0:0:0:0:1", "10.0.0.1", "::1"})
	if want := []string{"10.0.0.1", "::1", "localhost", "velrod.lan"}; !slices.Equal(got, want) {
		t.Errorf("canonical = %v, want %v", got, want)
	}
}

func TestFingerprintIsColonSeparatedHex(t *testing.T) {
	cert, err := generate(localNames, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if f := Fingerprint(cert.Leaf); !regexp.MustCompile(`^[0-9A-F]{2}(:[0-9A-F]{2}){31}$`).MatchString(f) {
		t.Errorf("Fingerprint = %q, want 32 bytes in uppercase hex, colon-separated", f)
	}
}

func testBox(t *testing.T, fill byte) *secrets.Box {
	t.Helper()
	b, err := secrets.New(bytes.Repeat([]byte{fill}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestOwnIsKeptUntilItsNamesChange(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool, testBox(t, 1))
	ctx := t.Context()

	first, err := NewOwn(ctx, store, []string{"velrod.lan"})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(first.Certificate()); !slices.Equal(got, []string{"127.0.0.1", "::1", "localhost", "velrod.lan"}) {
		t.Fatalf("names = %v", got)
	}
	// A restart with the same names serves the same certificate
	same, err := NewOwn(ctx, store, []string{"velrod.lan"})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Certificate().Equal(same.Certificate()) {
		t.Fatal("a restart with the same names made a new certificate")
	}
	// Another name makes a new one, which replaces the stored one
	renamed, err := NewOwn(ctx, store, []string{"velrod.lan", "velrod.home.arpa"})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Certificate().Equal(first.Certificate()) || !slices.Contains(renamed.Certificate().DNSNames, "velrod.home.arpa") {
		t.Fatalf("names = %v, want a new certificate with velrod.home.arpa", renamed.Certificate().DNSNames)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tls_certificates`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("%d certificates stored (err %v), want 1", count, err)
	}
	stored, err := store.load(ctx)
	if err != nil || !stored.Leaf.Equal(renamed.Certificate()) {
		t.Fatalf("stored certificate isn't the new one (err %v)", err)
	}
}

// Two processes that both find the certificate due keep the one stored first.
func TestOwnIsReplacedBeforeItExpiresOnce(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := NewStore(pool, testBox(t, 1))
	ctx := t.Context()

	a, err := NewOwn(ctx, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewOwn(ctx, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := a.Certificate()

	// Still 31 days to go
	if err := a.renewIfDue(ctx, old.NotAfter.Add(-31*24*time.Hour)); err != nil || !a.Certificate().Equal(old) {
		t.Fatalf("replaced 31 days before it expires (err %v)", err)
	}
	due := old.NotAfter.Add(-29 * 24 * time.Hour)
	if err := a.renewIfDue(ctx, due); err != nil {
		t.Fatal(err)
	}
	if err := b.renewIfDue(ctx, due); err != nil {
		t.Fatal(err)
	}
	if a.Certificate().Equal(old) || !a.Certificate().Equal(b.Certificate()) {
		t.Fatal("want both to serve one new certificate")
	}
	if !a.Certificate().NotBefore.Before(due) || !a.Certificate().NotAfter.After(due.Add(lifetime-2*time.Hour)) {
		t.Fatalf("new certificate is valid from %v to %v", a.Certificate().NotBefore, a.Certificate().NotAfter)
	}
}

func TestOwnNeedsTheEncryptionKeyItWasStoredWith(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	if _, err := NewOwn(t.Context(), NewStore(pool, testBox(t, 1)), nil); err != nil {
		t.Fatal(err)
	}
	_, err := NewOwn(t.Context(), NewStore(pool, testBox(t, 2)), nil)
	if err == nil || !strings.Contains(err.Error(), secrets.KeyEnv) {
		t.Fatalf("NewOwn with another key = %v, want an error naming %s", err, secrets.KeyEnv)
	}
}

// A browser that trusts the certificate connects at localhost.
func TestOwnServesTLS(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	own, err := NewOwn(t.Context(), NewStore(pool, testBox(t, 1)), nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: own.GetCertificate})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()

	roots := x509.NewCertPool()
	roots.AddCert(own.Certificate())
	c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: roots, ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := c.ConnectionState().PeerCertificates[0]; !got.Equal(own.Certificate()) {
		t.Fatal("served another certificate")
	}
}
