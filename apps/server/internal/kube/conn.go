package kube

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// Conn is a connection to one cluster's API server as one of Velrod's accounts: client-go clients that reach it through
// an SSH login to the control plane, as kubectl there does, with the account's token, renewed before it expires. A
// login that dropped is opened again for the next request. The login runs Velrod's scripts there as root too.
type Conn struct {
	planes  *ControlPlanes
	cluster clusters.Cluster
	account Account
	now     func() time.Time
	// Clients reach the API server through the login, and Dynamic does for the types of what's installed in the cluster
	Clients kubernetes.Interface
	Dynamic dynamic.Interface
	config  *rest.Config

	mu     sync.Mutex
	login  *remote.RootLogin
	closed bool
	// tokenMu holds renewals of access, which go through the login and so take mu
	tokenMu sync.Mutex
	access  *Access
}

// Connect logs in to the cluster's control plane and gets a token for the account, giving the account its access first
// when the cluster's is missing or another Velrod's. It returns a *LoginError when the cluster or the server is why it
// couldn't log in.
func (p *ControlPlanes) Connect(ctx context.Context, cl clusters.Cluster, a Account) (*Conn, error) {
	login, err := p.LogIn(ctx, cl)
	if err != nil {
		return nil, err
	}
	access, err := ReadAccess(ctx, login, a)
	if err != nil {
		login.Close()
		return nil, fmt.Errorf("get a token for %s: %w", a.Name, err)
	}
	c := &Conn{planes: p, cluster: cl, account: a, now: time.Now, login: login, access: access}
	cfg := &rest.Config{
		Host:            access.Server.String(),
		TLSClientConfig: rest.TLSClientConfig{CAData: access.CAData},
		Dial:            c.dial,
		// None between the control plane and its own API server, whichever Velrod's server reads images through
		Proxy:     func(*http.Request) (*url.URL, error) { return nil, nil },
		UserAgent: "velrod",
		QPS:       20,
		Burst:     40,
		// Not client-go's default, which prints each to stderr
		WarningHandlerWithContext: warnings{cluster: cl.Name},
	}
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return bearer{next: rt, conn: c} })
	c.config = cfg
	if c.Clients, err = kubernetes.NewForConfig(cfg); err == nil {
		c.Dynamic, err = dynamic.NewForConfig(cfg)
	}
	if err != nil {
		login.Close()
		return nil, err
	}
	return c, nil
}

// errClosed is a request still on its way as the connection was closed, which must not open it again.
var errClosed = errors.New("the connection to the cluster was closed")

// Root is the login to the control plane, as root, logged in again if it dropped.
func (c *Conn) Root(ctx context.Context) (*remote.RootLogin, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errClosed
	}
	if c.login == nil {
		login, err := c.planes.LogIn(ctx, c.cluster)
		if err != nil {
			return nil, err
		}
		c.login = login
	}
	return c.login, nil
}

// Close logs out of the control plane, ending every connection through the login.
func (c *Conn) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.login != nil {
		c.login.Close()
		c.login = nil
	}
}

// through does something through the login. What the login can't do may mean it dropped, so it logs in again, once.
func through[T any](ctx context.Context, c *Conn, do func(*remote.RootLogin) (T, error)) (T, error) {
	var none T
	login, err := c.Root(ctx)
	if err != nil {
		return none, err
	}
	done, err := do(login)
	if err == nil || ctx.Err() != nil {
		return done, err
	}
	c.drop(login)
	if login, err = c.Root(ctx); err != nil {
		return none, err
	}
	return do(login)
}

// dial connects to the API server from the control plane, through the login.
func (c *Conn) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	return through(ctx, c, func(login *remote.RootLogin) (net.Conn, error) { return login.DialContext(ctx, network, addr) })
}

// drop closes the login when it's still the one in use, so the next request logs in again.
func (c *Conn) drop(login *remote.RootLogin) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.login == login {
		login.Close()
		c.login = nil
	}
}

// token is the account's token, a new one once the last is about to expire or the API server refused it.
func (c *Conn) token(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.access.Fresh(c.now()) {
		return c.access.Token, nil
	}
	access, err := through(ctx, c, func(login *remote.RootLogin) (*Access, error) { return ReadAccess(ctx, login, c.account) })
	if err != nil {
		return "", fmt.Errorf("get a new token for %s: %w", c.account.Name, err)
	}
	c.access = access
	return access.Token, nil
}

// forget lets the token go, as when the API server refused it, so the next request gets another.
func (c *Conn) forget(token string) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.access != nil && c.access.Token == token {
		c.access.Expires = time.Time{}
	}
}

// bearer puts the account's token on each request to the API server.
type bearer struct {
	next http.RoundTripper
	conn *Conn
}

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := b.conn.token(req.Context())
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := b.next.RoundTrip(req)
	if err == nil && res.StatusCode == http.StatusUnauthorized {
		b.conn.forget(token)
	}
	return res, err
}

// warnings keeps the API server's warnings, such as Pod Security's of a root image, in Velrod's log at debug level:
// what matters of them, a deploy's log says in its own words.
type warnings struct{ cluster string }

func (w warnings) HandleWarningHeaderWithContext(ctx context.Context, _ int, _ string, text string) {
	slog.DebugContext(ctx, "the kubernetes api server warned", "cluster", w.cluster, "warning", text)
}
