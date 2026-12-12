package tlscerts

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newPair makes a certificate valid from now, as a CA might issue one.
func newPair(t *testing.T, now time.Time) *tls.Certificate {
	t.Helper()
	cert, err := generate([]string{"velrod.example.com"}, now)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// writePEM writes cert or its key as PEM to name, dated modified, as a renewal on another second would.
func writePEM(t *testing.T, name string, block *pem.Block, modified time.Time) {
	t.Helper()
	if err := os.WriteFile(name, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func certPEM(cert *tls.Certificate) *pem.Block {
	return &pem.Block{Type: "CERTIFICATE", Bytes: cert.Leaf.Raw}
}

func keyPEM(t *testing.T, cert *tls.Certificate) *pem.Block {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return &pem.Block{Type: "PRIVATE KEY", Bytes: der}
}

func served(t *testing.T, f *Files) *x509.Certificate {
	t.Helper()
	cert, err := f.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	return cert.Leaf
}

func TestLoadFilesRefusesFilesThatDontLoad(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	a, b := newPair(t, time.Now()), newPair(t, time.Now())
	if _, err := LoadFiles(certFile, keyFile); err == nil {
		t.Error("LoadFiles read files that don't exist")
	}
	writePEM(t, certFile, certPEM(a), time.Now())
	writePEM(t, keyFile, keyPEM(t, b), time.Now())
	if _, err := LoadFiles(certFile, keyFile); err == nil {
		t.Error("LoadFiles took a key that isn't the certificate's")
	}
}

func TestFilesAreReadAgainWhenTheyChange(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	day := time.Now().Add(-time.Hour)
	a := newPair(t, time.Now())
	writePEM(t, certFile, certPEM(a), day)
	writePEM(t, keyFile, keyPEM(t, a), day)

	f, err := LoadFiles(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if !served(t, f).Equal(a.Leaf) {
		t.Fatal("serves another certificate than the files'")
	}

	b := newPair(t, time.Now())
	writePEM(t, certFile, certPEM(b), day.Add(time.Minute))
	writePEM(t, keyFile, keyPEM(t, b), day.Add(time.Minute))
	if !served(t, f).Equal(b.Leaf) || !f.Certificate().Equal(b.Leaf) {
		t.Fatal("didn't read the renewed files")
	}

	// A renewal part way: the new certificate is written, its key not yet
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	c := newPair(t, time.Now())
	writePEM(t, certFile, certPEM(c), day.Add(2*time.Minute))
	for range 3 {
		if !served(t, f).Equal(b.Leaf) {
			t.Fatal("stopped serving the certificate read before while its files don't match")
		}
	}
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 {
		t.Fatalf("logged %d errors for one version of the files, want 1", n)
	}
	writePEM(t, keyFile, keyPEM(t, c), day.Add(2*time.Minute))
	if !served(t, f).Equal(c.Leaf) {
		t.Fatal("didn't read the files once the renewal finished")
	}
}

func TestFilesMissingForAMomentAreReadOnceBack(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	a, b := newPair(t, time.Now()), newPair(t, time.Now())
	writePEM(t, certFile, certPEM(a), time.Now().Add(-time.Hour))
	writePEM(t, keyFile, keyPEM(t, a), time.Now().Add(-time.Hour))
	f, err := LoadFiles(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	if !served(t, f).Equal(a.Leaf) {
		t.Fatal("stopped serving while a file is missing")
	}
	writePEM(t, certFile, certPEM(b), time.Now())
	writePEM(t, keyFile, keyPEM(t, b), time.Now())
	if !served(t, f).Equal(b.Leaf) {
		t.Fatal("didn't read the files once they were back")
	}
}

// certbot keeps each renewal in its own files, and points the same links at the newest.
func TestFilesFollowLinksToRenewedFiles(t *testing.T) {
	dir := t.TempDir()
	link := func(name, target string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		_ = os.Remove(path)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a, b := newPair(t, time.Now()), newPair(t, time.Now())
	modified := time.Now().Add(-time.Hour)
	for i, pair := range []*tls.Certificate{a, b} {
		writePEM(t, filepath.Join(dir, fmt.Sprintf("cert%d.pem", i+1)), certPEM(pair), modified.Add(time.Duration(i)*time.Minute))
		writePEM(t, filepath.Join(dir, fmt.Sprintf("key%d.pem", i+1)), keyPEM(t, pair), modified.Add(time.Duration(i)*time.Minute))
	}
	f, err := LoadFiles(link("cert.pem", "cert1.pem"), link("key.pem", "key1.pem"))
	if err != nil {
		t.Fatal(err)
	}
	link("cert.pem", "cert2.pem")
	link("key.pem", "key2.pem")
	if !served(t, f).Equal(b.Leaf) {
		t.Fatal("didn't follow the links to the renewed files")
	}
}

func TestFilesWarnOfACertificateBrowsersRefuse(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for _, c := range []struct {
		name  string
		from  time.Time
		warns string
	}{
		{"valid", time.Now(), ""},
		{"expired", time.Now().Add(-lifetime - 24*time.Hour), "has expired"},
		{"not valid yet", time.Now().Add(48 * time.Hour), "isn't valid yet"},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs.Reset()
			pair := newPair(t, c.from)
			writePEM(t, certFile, certPEM(pair), time.Now())
			writePEM(t, keyFile, keyPEM(t, pair), time.Now())
			f, err := LoadFiles(certFile, keyFile)
			if err != nil {
				t.Fatal(err)
			}
			// Still served, for whoever goes on past the browser's warning
			if !f.Certificate().Equal(pair.Leaf) {
				t.Fatal("doesn't serve the certificate in the files")
			}
			if warned := strings.Contains(logs.String(), "level=WARN"); warned != (c.warns != "") || !strings.Contains(logs.String(), c.warns) {
				t.Fatalf("logged %q, want a warning that it %s", logs.String(), c.warns)
			}
		})
	}
}
