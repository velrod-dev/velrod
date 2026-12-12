package tlscerts

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"
)

// Files is a certificate the operator keeps in PEM files, such as one from Let's Encrypt. It's read again whenever
// either file changes, as a renewal does, so the API serves the new one without a restart. It's safe for concurrent
// use, as a tls.Config's GetCertificate.
type Files struct {
	certFile, keyFile string
	mu                sync.Mutex
	cert              *tls.Certificate
	// seen says which versions of the files were read last, whether they loaded or not
	seen stamp
}

// stamp tells one version of the files from another, by their sizes and modification times. Stat follows symlinks, so
// a renewal that points a link at new files, as certbot's does, changes it too. A file that's missing reads as zero.
type stamp [2]struct {
	size     int64
	modified time.Time
}

// LoadFiles reads the certificate in certFile, with any intermediates after it, and its private key in keyFile.
func LoadFiles(certFile, keyFile string) (*Files, error) {
	f := &Files{certFile: certFile, keyFile: keyFile}
	f.seen = f.stamp()
	if err := f.load(time.Now()); err != nil {
		return nil, err
	}
	return f, nil
}

// Certificate is the certificate served now.
func (f *Files) Certificate() *x509.Certificate {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cert.Leaf
}

// GetCertificate returns the certificate to serve, reading the files again first if they've changed. Should they not
// load, as when a renewal has written one file but not yet the other, it serves the one it has, and reads them again
// once they change again. Each version of the files is read once, so one that doesn't load is reported once.
func (f *Files) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if read := f.stamp(); read != f.seen {
		f.seen = read
		if err := f.load(time.Now()); err != nil {
			slog.Error("couldn't read the tls certificate again, so the one read before is still served", "err", err)
		} else {
			slog.Info("read the tls certificate again, as its files changed", "file", f.certFile,
				"expires", f.cert.Leaf.NotAfter.Format(time.DateOnly), "fingerprint", Fingerprint(f.cert.Leaf))
		}
	}
	return f.cert, nil
}

func (f *Files) stamp() stamp {
	var s stamp
	for i, name := range []string{f.certFile, f.keyFile} {
		if info, err := os.Stat(name); err == nil {
			s[i].size, s[i].modified = info.Size(), info.ModTime()
		}
	}
	return s
}

// load reads the files, and warns when the certificate in them isn't valid at now, which every browser refuses. It's
// served all the same, so the API stays reachable to anyone who goes on past the browser's warning.
func (f *Files) load(now time.Time) error {
	cert, err := tls.LoadX509KeyPair(f.certFile, f.keyFile)
	if err != nil {
		return fmt.Errorf("load the TLS certificate in %s and %s: %w", f.certFile, f.keyFile, err)
	}
	switch leaf := cert.Leaf; {
	case now.After(leaf.NotAfter):
		slog.Warn("the tls certificate has expired, so browsers refuse it: replace its files", "file", f.certFile,
			"expired", leaf.NotAfter.Format(time.DateOnly))
	case now.Before(leaf.NotBefore):
		slog.Warn("the tls certificate isn't valid yet, so browsers refuse it: check the server's clock", "file", f.certFile,
			"validFrom", leaf.NotBefore.Format(time.DateTime))
	}
	f.cert = &cert
	return nil
}
