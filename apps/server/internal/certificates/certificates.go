// Package certificates makes the TLS certificates of projects' services, each signed by an authority of its project's own,
// and keeps them, their keys sealed.
package certificates

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
	"github.com/velrod-dev/velrod/apps/server/internal/tlscerts"
)

const (
	year = 365 * 24 * time.Hour
	// People keep the authority to check the project's services by, so it outlasts them
	authorityLifetime = 30 * year
	lifetime          = 10 * year
	// A deploy replaces a certificate this long before it expires
	renewBefore = year
	// Room for a client whose clock is a little behind
	backdate = time.Hour
)

// Certificate is a service's certificate with its key, and the authority that signed it, each as PEM.
type Certificate struct {
	Authority, Certificate, Key []byte
}

// Names reports whether a client that checks the certificate takes it for one of the address, a host name or an IP address.
func (c Certificate) Names(address string) bool {
	leaf, _, err := parse(c.Certificate, c.Key)
	return err == nil && leaf.VerifyHostname(address) == nil
}

// Store keeps projects' authorities and their services' certificates in Postgres.
type Store struct {
	pool *pgxpool.Pool
	box  *secrets.Box
}

// NewStore returns a Store backed by pool, which seals keys with box.
func NewStore(pool *pgxpool.Pool, box *secrets.Box) *Store { return &Store{pool: pool, box: box} }

func authorityLabel(environment uuid.UUID) string { return "authority-key:" + environment.String() }
func keyLabel(service uuid.UUID) string           { return "certificate-key:" + service.String() }

// For returns the service's certificate, making one when it has none, or the one it has is for other names or expires within
// a year.
func (s *Store) For(ctx context.Context, environment, service uuid.UUID, names []string, now time.Time) (c *Certificate, made bool, err error) {
	names = tlscerts.Canonical(names)
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		authority, authorityPEM, authorityKey, err := s.authority(ctx, tx, environment, now)
		if err != nil {
			return err
		}
		had, err := s.read(ctx, tx, service)
		if err != nil {
			return err
		}
		if had != nil {
			leaf, _, err := parse(had.Certificate, had.Key)
			if err != nil {
				return err
			}
			if now.Before(leaf.NotAfter.Add(-renewBefore)) && slices.Equal(tlscerts.Names(leaf), names) {
				c = had
				return nil
			}
		}
		template := &x509.Certificate{
			Subject:   pkix.Name{CommonName: "Velrod service"},
			NotBefore: now.Add(-backdate), NotAfter: now.Add(lifetime),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			BasicConstraintsValid: true,
		}
		tlscerts.SetNames(template, names)
		cert, key, err := sign(template, authority, authorityKey)
		if err != nil {
			return err
		}
		c, made = &Certificate{Authority: authorityPEM, Certificate: cert, Key: key}, true
		_, err = tx.Exec(ctx, `INSERT INTO service_certificates (service_id, environment_id, certificate, key) VALUES ($1, $2, $3, $4)
			ON CONFLICT (service_id) DO UPDATE SET certificate = EXCLUDED.certificate, key = EXCLUDED.key, created_at = now()`,
			service, environment, string(cert), s.box.Seal(key, keyLabel(service)))
		return err
	})
	return c, made, err
}

// Current returns the certificate the service has, whatever it's for, or nil when it has none.
func (s *Store) Current(ctx context.Context, service uuid.UUID) (*Certificate, error) {
	return s.read(ctx, s.pool, service)
}

// Authority returns the authority the environment's certificates are signed by, as PEM, empty until it has one.
func (s *Store) Authority(ctx context.Context, environment uuid.UUID) (string, error) {
	var cert string
	err := s.pool.QueryRow(ctx, `SELECT certificate FROM environment_authorities WHERE environment_id = $1`, environment).Scan(&cert)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return cert, err
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Store) read(ctx context.Context, q querier, service uuid.UUID) (*Certificate, error) {
	var authority, cert string
	var sealed []byte
	err := q.QueryRow(ctx, `SELECT a.certificate, c.certificate, c.key FROM service_certificates c
		JOIN environment_authorities a ON a.environment_id = c.environment_id WHERE c.service_id = $1`, service).Scan(&authority, &cert, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := s.box.Open(sealed, keyLabel(service))
	return &Certificate{Authority: []byte(authority), Certificate: []byte(cert), Key: key}, err
}

// authority reads the environment's authority in tx, making it the first time. Its row stays locked, so of two deploys at
// once, each makes its certificate in turn.
func (s *Store) authority(ctx context.Context, tx pgx.Tx, environment uuid.UUID, now time.Time) (*x509.Certificate, []byte, *ecdsa.PrivateKey, error) {
	read := func() (cert string, sealed []byte, err error) {
		err = tx.QueryRow(ctx, `SELECT certificate, key FROM environment_authorities WHERE environment_id = $1 FOR UPDATE`, environment).Scan(&cert, &sealed)
		return cert, sealed, err
	}
	cert, sealed, err := read()
	if errors.Is(err, pgx.ErrNoRows) {
		template := &x509.Certificate{
			Subject:   pkix.Name{CommonName: "Velrod project authority"},
			NotBefore: now.Add(-backdate), NotAfter: now.Add(authorityLifetime),
			KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		}
		made, key, err := sign(template, nil, nil)
		if err != nil {
			return nil, nil, nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO environment_authorities (environment_id, certificate, key) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			environment, string(made), s.box.Seal(key, authorityLabel(environment))); err != nil {
			return nil, nil, nil, err
		}
		// Another deploy may have made it first
		if cert, sealed, err = read(); err != nil {
			return nil, nil, nil, err
		}
	} else if err != nil {
		return nil, nil, nil, err
	}
	key, err := s.box.Open(sealed, authorityLabel(environment))
	if err != nil {
		return nil, nil, nil, err
	}
	parsed, private, err := parse([]byte(cert), key)
	return parsed, []byte(cert), private, err
}

// sign makes a key and a certificate for it of the template, signed by the authority, or by itself without one, as PEM.
func sign(template, authority *x509.Certificate, authorityKey *ecdsa.PrivateKey) (cert, key []byte, err error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	if authority == nil {
		authority, authorityKey = template, private
	}
	der, err := x509.CreateCertificate(rand.Reader, template, authority, private.Public(), authorityKey)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

func parse(cert, key []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certBlock, _ := pem.Decode(cert)
	keyBlock, _ := pem.Decode(key)
	if certBlock == nil || keyBlock == nil {
		return nil, nil, errors.New("a stored certificate isn't PEM")
	}
	parsed, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	private, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	ec, ok := private.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("a stored key is a %T", private)
	}
	return parsed, ec, nil
}
