package connect

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// discoverTimeout bounds reading a cluster: logging in, which gives up after 15 s, checking root access, and read.sh,
// whose every kubectl read gives up after 10 s
const discoverTimeout = time.Minute

// SignerSource gives Velrod's own SSH key, which it logs in to servers with.
type SignerSource interface {
	Signer(ctx context.Context) (ssh.Signer, error)
}

// UnreadError says, in a sentence for the person to act on, why Velrod couldn't read a cluster from the server it was
// given: it couldn't log in, or run commands as root, the server isn't a kubeadm control plane, or the API server
// didn't answer.
type UnreadError struct {
	Reason string
}

func (e *UnreadError) Error() string { return e.Reason }

// session is a login to a server, as a *remote.Client is.
type session interface {
	runner
	Close() error
}

type dialFunc func(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (session, error)

func dialSSH(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (session, error) {
	c, err := remote.Dial(ctx, t, signer, known)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Connector takes in clusters Velrod didn't create, logged in to their servers with Velrod's own key.
type Connector struct {
	keys SignerSource
	dial dialFunc
}

// NewConnector returns a Connector that logs in with the key keys gives.
func NewConnector(keys SignerSource) *Connector {
	return &Connector{keys: keys, dial: dialSSH}
}

// Discover logs in to the control plane at t and reads its cluster, changing nothing. It returns an *UnreadError when
// the server or the login is why it couldn't, and another error when Velrod's own key couldn't be read.
func (c *Connector) Discover(ctx context.Context, t remote.Target) (Found, error) {
	signer, err := c.keys.Signer(ctx)
	if err != nil {
		return Found{}, fmt.Errorf("read Velrod's SSH key: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	s, err := c.dial(ctx, t, signer, nil)
	if err != nil {
		return Found{}, &UnreadError{precheck.LoginProblem(t, err)}
	}
	defer s.Close()
	root, sudo := precheck.CheckSudo(ctx, s, t.User)
	if sudo.Status == precheck.Failed {
		return Found{}, &UnreadError{sudo.Message}
	}
	f, err := Read(ctx, s, root)
	if errors.Is(err, context.DeadlineExceeded) {
		return Found{}, &UnreadError{fmt.Sprintf("%s took longer than %s to say what its cluster is, so Velrod stopped waiting.", t.Address, discoverTimeout)}
	}
	if err != nil {
		return Found{}, &UnreadError{prose.Sentence(err)}
	}
	return f, nil
}
