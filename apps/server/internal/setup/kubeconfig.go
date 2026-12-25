package setup

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"path"
	"regexp"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// sameAsAdminConf is whether user's kubeconfig is still a copy of the admin kubeconfig, as setup gave it: the same, or the
// one from before a renewal that stopped before it gave a new one.
func (s *stageChanges) sameAsAdminConf(ctx context.Context, user string) (bool, error) {
	out, ok, err := s.read(ctx, "getent passwd "+remote.Quote(user)+" | cut -d: -f6")
	if err != nil || !ok || strings.TrimSpace(out) == "" {
		return false, err
	}
	copied := remote.Quote(path.Join(strings.TrimSpace(out), ".kube", "config"))
	if _, same, err := s.read(ctx, "cmp -s "+adminConf+" "+copied); err != nil || same {
		return same, err
	}
	// Their keys stay on the node
	const withoutKey = "grep -v client-key-data: "
	admin, _, err := s.read(ctx, withoutKey+adminConf)
	if err != nil {
		return false, err
	}
	theirs, _, err := s.read(ctx, withoutKey+copied)
	return outdatedCopy(admin, theirs), err
}

var clientCertificate = regexp.MustCompile(`(?m)^ *client-certificate-data: *(\S+)$`)

// outdatedCopy is whether the kubeconfig theirs is a copy of admin from before its certificate was renewed: all else is the
// same, and its certificate is the same user's and expires sooner. Another certificate is one they chose.
func outdatedCopy(admin, theirs string) bool {
	if clientCertificate.ReplaceAllString(admin, "") != clientCertificate.ReplaceAllString(theirs, "") {
		return false
	}
	current, old := certificateIn(admin), certificateIn(theirs)
	return current != nil && old != nil && bytes.Equal(old.RawSubject, current.RawSubject) && old.NotAfter.Before(current.NotAfter)
}

// certificateIn is the user's certificate in a kubeconfig, or nil when it has none, or more than one.
func certificateIn(kubeconfig string) *x509.Certificate {
	found := clientCertificate.FindAllStringSubmatch(kubeconfig, 2)
	if len(found) != 1 {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(found[0][1])
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return cert
}
