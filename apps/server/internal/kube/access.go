package kube

import (
	"context"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

//go:embed access.sh
var accessScript string

// renewBefore is how long before its token expires Velrod gets another
const renewBefore = 15 * time.Minute

// Root runs scripts as root on a control plane, as a *remote.RootLogin does.
type Root interface {
	AsRoot(ctx context.Context, script string, stdin io.Reader) (remote.Output, error)
}

// Access is a token for one of Velrod's accounts, with where the cluster's API server is and the CA that signs the API
// server's certificate, which kubelets' may chain to too.
type Access struct {
	Token   string
	Expires time.Time
	// Server is the API server's address, as the control plane's admin.conf gives it, which Velrod reaches from the
	// control plane, as kubectl there does
	Server *url.URL
	CA     *x509.CertPool
	// CAData is the CA's certificate in PEM, as client-go takes it
	CAData []byte
}

// ReadAccess gets a new token for the account, through the control plane's login, with how to reach the API server.
// It gives the account its access first when the cluster's is missing or another Velrod's.
func ReadAccess(ctx context.Context, cp Root, a Account) (*Access, error) {
	script := Prelude + a.Ensure() + "account=" + remote.Quote(a.Name) + "\n" + accessScript
	out, err := cp.AsRoot(ctx, script, nil)
	if err != nil || out.ExitCode != 0 {
		return nil, remote.Err(err, out)
	}
	return parseAccess(string(out.Stdout))
}

func parseAccess(out string) (*Access, error) {
	s := remote.Sections(out)
	a := &Access{Token: strings.TrimSpace(s["token"])}
	var err error
	if a.Expires, err = tokenExpiry(a.Token); err != nil {
		return nil, err
	}
	server := strings.TrimSpace(s["server"])
	if a.Server, err = url.Parse(server); err != nil || a.Server.Scheme != "https" || a.Server.Host == "" {
		return nil, fmt.Errorf("admin.conf names no API server Velrod can read: %q", server)
	}
	a.CA, a.CAData = x509.NewCertPool(), []byte(s["ca"])
	if !a.CA.AppendCertsFromPEM(a.CAData) {
		return nil, errors.New("admin.conf holds no CA certificate Velrod can read")
	}
	return a, nil
}

// tokenExpiry reads when a service account token expires, from the exp claim of the JWT it is. Velrod only reads the
// claim to know when to get another: the API server checks the token.
func tokenExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("kubectl create token printed no token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Exp == 0 {
		return time.Time{}, errors.New("the account's token says nothing of when it expires")
	}
	return time.Unix(claims.Exp, 0), nil
}

// Fresh reports whether the token lasts a while yet, so Velrod needn't get another.
func (a *Access) Fresh(now time.Time) bool {
	return a != nil && now.Add(renewBefore).Before(a.Expires)
}
