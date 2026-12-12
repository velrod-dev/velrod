package tlscerts

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/velrod-dev/velrod/apps/server/internal/secrets"
)

// privateKeyLabel ties sealed private keys to their column, so no other secret can stand in.
const privateKeyLabel = "tls_certificates.private_key"

// Store keeps Velrod's own certificate in Postgres, with its private key encrypted by box.
type Store struct {
	pool *pgxpool.Pool
	box  *secrets.Box
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool, box *secrets.Box) *Store {
	return &Store{pool: pool, box: box}
}

// load returns the stored certificate with its private key, or nil when there's none yet.
func (s *Store) load(ctx context.Context) (*tls.Certificate, error) {
	var der, sealed []byte
	err := s.pool.QueryRow(ctx, `SELECT certificate, private_key FROM tls_certificates`).Scan(&der, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	keyDER, err := s.box.Open(sealed, privateKeyLabel)
	if err != nil {
		return nil, fmt.Errorf("open Velrod's TLS private key: %s must be the key that was set when the certificate was made: %w", secrets.KeyEnv, err)
	}
	key, err := x509.ParsePKCS8PrivateKey(keyDER)
	if err != nil {
		return nil, fmt.Errorf("parse Velrod's TLS private key: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse Velrod's TLS certificate: %w", err)
	}
	// Velrod makes ECDSA keys only
	if ecKey, ok := key.(*ecdsa.PrivateKey); !ok || !ecKey.PublicKey.Equal(leaf.PublicKey) {
		return nil, errors.New("velrod's TLS private key doesn't match its certificate")
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

// replace stores fresh in place of old, the certificate last read, or none, and returns the one stored then. When two
// processes replace the same certificate at once, the first to store keeps it, and the other gets the first one's.
func (s *Store) replace(ctx context.Context, old, fresh *tls.Certificate) (*tls.Certificate, error) {
	keyDER, err := x509.MarshalPKCS8PrivateKey(fresh.PrivateKey)
	if err != nil {
		return nil, err
	}
	sealed := s.box.Seal(keyDER, privateKeyLabel)
	if old == nil {
		_, err = s.pool.Exec(ctx, `INSERT INTO tls_certificates (certificate, private_key) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			fresh.Leaf.Raw, sealed)
	} else {
		_, err = s.pool.Exec(ctx, `UPDATE tls_certificates SET certificate = $1, private_key = $2, created_at = now() WHERE certificate = $3`,
			fresh.Leaf.Raw, sealed, old.Leaf.Raw)
	}
	if err != nil {
		return nil, err
	}
	stored, err := s.load(ctx)
	if err == nil && stored == nil {
		err = errors.New("velrod's TLS certificate went missing as it was stored")
	}
	return stored, err
}
