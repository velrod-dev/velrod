package connect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// readTimeout bounds reading a cluster: logging in, which gives up after 15 s, checking root access and which server
// it is, and read.sh, whose every kubectl read gives up after 10 s
const readTimeout = time.Minute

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

// dialFunc logs in to a server, and returns the host key it presented.
type dialFunc func(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (session, ssh.PublicKey, error)

func dialSSH(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (session, ssh.PublicKey, error) {
	c, err := remote.Dial(ctx, t, signer, known)
	if err != nil {
		return nil, nil, err
	}
	return c, c.HostKey, nil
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
	signer, err := c.signer(ctx)
	if err != nil {
		return Found{}, err
	}
	f, l, err := c.read(ctx, signer, t)
	if err != nil {
		return Found{}, err
	}
	l.Close()
	return f, nil
}

func (c *Connector) signer(ctx context.Context) (ssh.Signer, error) {
	signer, err := c.keys.Signer(ctx)
	if err != nil {
		return nil, fmt.Errorf("read Velrod's SSH key: %w", err)
	}
	return signer, nil
}

// read logs in to the control plane at t and reads its cluster, returning the login, which the caller closes, or an
// *UnreadError.
func (c *Connector) read(ctx context.Context, signer ssh.Signer, t remote.Target) (Found, *login, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	l, why := c.logIn(ctx, signer, t)
	if l == nil {
		return Found{}, nil, &UnreadError{why}
	}
	f, err := readCluster(ctx, l)
	if err != nil {
		l.Close()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Found{}, nil, &UnreadError{fmt.Sprintf("%s took longer than %s to say what its cluster is, so Velrod stopped waiting.", t.Address, readTimeout)}
	}
	if err != nil {
		return Found{}, nil, &UnreadError{prose.Sentence(err)}
	}
	return f, l, nil
}

// login is Velrod logged in to a server, where it runs commands as root, directly or through sudo.
type login struct {
	session
	root bool
	// hostKey is the SSH host key the server presented, and server which server it is
	hostKey ssh.PublicKey
	server  nodes.Identity
}

// logIn logs in to t, checks Velrod can run commands as root there, and reads which server it reached. When it can't,
// it returns why, in a sentence for the person to act on.
func (c *Connector) logIn(ctx context.Context, signer ssh.Signer, t remote.Target) (*login, string) {
	s, key, err := c.dial(ctx, t, signer, nil)
	if err != nil {
		return nil, precheck.LoginProblem(t, err)
	}
	root, sudo := precheck.CheckSudo(ctx, s, t.User)
	if sudo.Status == precheck.Failed {
		s.Close()
		return nil, sudo.Message
	}
	l := &login{session: s, root: root, hostKey: key}
	out, err := l.asRoot(ctx, nodes.IdentityCommand)
	id, ok := nodes.ParseIdentity(string(out.Stdout))
	if err != nil || out.ExitCode != 0 || !ok {
		s.Close()
		return nil, fmt.Sprintf("Velrod couldn't read the machine ID of %s: %s", t.Address, prose.EndSentence(failure(err, out)))
	}
	l.server = id
	return l, ""
}

// asRoot runs script under bash as root, through sudo unless the login is root's.
func (l *login) asRoot(ctx context.Context, script string) (remote.Output, error) {
	cmd := "bash -s"
	if !l.root {
		cmd = "sudo -n " + cmd
	}
	return l.Run(ctx, cmd, strings.NewReader(script))
}

// failure says why a command didn't print what it should have: the login's error, or the last thing it said on stderr.
func failure(err error, out remote.Output) string {
	switch line := remote.LastLine(string(out.Stderr)); {
	case err != nil:
		return err.Error()
	case line != "":
		return line
	case out.ExitCode != 0:
		return fmt.Sprintf("it exited with status %d", out.ExitCode)
	}
	return "it printed nothing"
}
