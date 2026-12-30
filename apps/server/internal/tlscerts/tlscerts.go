// Package tlscerts keeps the TLS certificate Velrod makes and signs for itself, which the API serves unless it's given
// one. It names every host Velrod is reached at, and a new one replaces it before it expires.
package tlscerts

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// The longest Apple's platforms take for a TLS server certificate, so one someone trusts on a Mac works there too
	lifetime = 825 * 24 * time.Hour
	// A new certificate replaces Velrod's own this long before it expires
	renewBefore = 30 * 24 * time.Hour
	// Room for a browser whose clock is a little behind the server's
	backdate = time.Hour
)

// Names Velrod's own certificate always has, for an SSH tunnel and requests from the server itself
var localNames = []string{"localhost", "127.0.0.1", "::1"}

// Source is a certificate the API serves, Velrod's own or one in files, as a tls.Config's GetCertificate.
type Source interface {
	// Certificate is the certificate served now.
	Certificate() *x509.Certificate
	GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error)
}

var (
	_ Source = (*Own)(nil)
	_ Source = (*Files)(nil)
)

// Own is the certificate Velrod makes for itself, for localhost and the hosts it's reached at. It's safe for concurrent
// use, as a tls.Config's GetCertificate.
type Own struct {
	store *Store
	names []string
	mu    sync.Mutex
	cert  *tls.Certificate
}

// NewOwn returns Velrod's own certificate for hosts. It makes one the first time, and a new one when the stored one
// doesn't name exactly localhost and hosts, or expires within 30 days. It opens the stored private key, so a changed
// encryption key stops the API as it starts, not at its first connection.
func NewOwn(ctx context.Context, store *Store, hosts []string) (*Own, error) {
	cert, err := store.load(ctx)
	if err != nil {
		return nil, err
	}
	o := &Own{store: store, names: Canonical(append(slices.Clone(localNames), hosts...)), cert: cert}
	if err := o.renewIfDue(ctx, time.Now()); err != nil {
		return nil, err
	}
	return o, nil
}

// Certificate is the certificate served now.
func (o *Own) Certificate() *x509.Certificate {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.cert.Leaf
}

// GetCertificate returns the certificate to serve, replacing it first when it's due. Should that fail, it serves the one
// it has, which is still valid for weeks.
func (o *Own) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.renewIfDue(hello.Context(), time.Now()); err != nil {
		slog.Error("couldn't replace velrod's tls certificate", "err", err)
	}
	return o.cert, nil
}

// renewIfDue makes a new certificate and stores it, when there's none, or the one there is expires soon or names other
// hosts. Another process may store its own first, which is then the one served.
func (o *Own) renewIfDue(ctx context.Context, now time.Time) error {
	if o.cert != nil && now.Before(o.cert.Leaf.NotAfter.Add(-renewBefore)) && slices.Equal(Names(o.cert.Leaf), o.names) {
		return nil
	}
	fresh, err := generate(o.names, now)
	if err != nil {
		return err
	}
	cert, err := o.store.replace(ctx, o.cert, fresh)
	if err != nil {
		return err
	}
	o.cert = cert
	slog.Info("made a new tls certificate", "names", strings.Join(o.names, ","), "expires", cert.Leaf.NotAfter.Format(time.DateOnly),
		"fingerprint", Fingerprint(cert.Leaf))
	return nil
}

// generate makes a self-signed certificate for a TLS server at names, host names and IP addresses, valid from now.
func generate(names []string, now time.Time) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		// Browsers match the names below, and show this one
		Subject:               pkix.Name{CommonName: "Velrod"},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(-backdate + lifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	SetNames(template, names)
	// A nil serial number gets a random one, so a browser never sees two certificates from Velrod with the same
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

// SetNames has the certificate be for names, host names and IP addresses.
func SetNames(cert *x509.Certificate, names []string) {
	cert.DNSNames, cert.IPAddresses = nil, nil
	for _, name := range names {
		if ip, err := netip.ParseAddr(name); err == nil {
			cert.IPAddresses = append(cert.IPAddresses, net.IP(ip.AsSlice()))
		} else {
			cert.DNSNames = append(cert.DNSNames, name)
		}
	}
}

// Names are the host names and IP addresses cert is for, as Canonical returns them.
func Names(cert *x509.Certificate) []string {
	all := slices.Clone(cert.DNSNames)
	for _, ip := range cert.IPAddresses {
		all = append(all, ip.String())
	}
	return Canonical(all)
}

// Canonical sorts names without duplicates, writing IP addresses in their shortest form.
func Canonical(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		if ip, err := netip.ParseAddr(name); err == nil {
			name = ip.Unmap().String()
		}
		out[i] = name
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Fingerprint is the SHA-256 fingerprint of cert, as browsers show it in their certificate viewers and
// `openssl x509 -fingerprint -sha256` prints it, for checking a certificate before trusting it.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	hex := make([]string, len(sum))
	for i, b := range sum {
		hex[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(hex, ":")
}
