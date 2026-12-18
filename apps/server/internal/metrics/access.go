package metrics

import (
	"bufio"
	"context"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/observer"
)

//go:embed access.sh
var accessScript string

// renewBefore is how long before its token expires Velrod gets another
const renewBefore = 15 * time.Minute

// access is Velrod's read-only account in a cluster: its token, and where its API server is, with the CA that signs
// the API server's certificate, which kubelets' may chain to too.
type access struct {
	token   string
	expires time.Time
	// server is the API server's address, as the control plane's admin.conf gives it, which Velrod reaches from the
	// control plane, as kubectl there does
	server *url.URL
	ca     *x509.CertPool
}

// kubeAPI is the cluster's API server, as the account reaches it through a control plane's login.
type kubeAPI struct {
	*access
	client *http.Client
}

// readAccess gets a new token for Velrod's account, through the control plane's login, with how to reach the API
// server. It gives the account its access first when the cluster's is missing or another Velrod's.
func readAccess(ctx context.Context, cp *link) (*access, error) {
	script := "revision=" + observer.Revision + "\napply() { " + observer.Apply + "; }\n" + accessScript
	out, err := cp.asRoot(ctx, script, strings.NewReader(observer.Manifest))
	if err != nil || out.ExitCode != 0 {
		return nil, outputErr(err, out)
	}
	return parseAccess(string(out.Stdout))
}

func parseAccess(out string) (*access, error) {
	s := sections(out)
	a := &access{token: strings.TrimSpace(s["token"])}
	var err error
	if a.expires, err = tokenExpiry(a.token); err != nil {
		return nil, err
	}
	server := strings.TrimSpace(s["server"])
	if a.server, err = url.Parse(server); err != nil || a.server.Scheme != "https" || a.server.Host == "" {
		return nil, fmt.Errorf("admin.conf names no API server Velrod can read: %q", server)
	}
	a.ca = x509.NewCertPool()
	if !a.ca.AppendCertsFromPEM([]byte(s["ca"])) {
		return nil, errors.New("admin.conf holds no CA certificate Velrod can read")
	}
	return a, nil
}

// sections splits what access.sh printed into its parts, by the name on the line "=== name" before each.
func sections(out string) map[string]string {
	parts := map[string]string{}
	var name string
	var body strings.Builder
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		if n, ok := strings.CutPrefix(sc.Text(), "=== "); ok {
			if name != "" {
				parts[name] = body.String()
			}
			name = n
			body.Reset()
			continue
		}
		body.WriteString(sc.Text() + "\n")
	}
	if name != "" {
		parts[name] = body.String()
	}
	return parts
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

// fresh reports whether the token lasts a while yet, so Velrod needn't get another.
func (a *access) fresh(now time.Time) bool {
	return a != nil && now.Add(renewBefore).Before(a.expires)
}

// nodes lists the cluster's Nodes.
func (api kubeAPI) nodes(ctx context.Context) ([]kubeNode, error) {
	var list struct {
		Items []kubeNode `json:"items"`
	}
	err := getJSON(ctx, api.client, api.server.JoinPath("/api/v1/nodes").String(), api.token, &list)
	return list.Items, err
}
