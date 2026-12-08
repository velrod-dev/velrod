package connect

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

type signerFunc func() (ssh.Signer, error)

func (f signerFunc) Signer(context.Context) (ssh.Signer, error) { return f() }

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// reaching is a server Velrod logs in to at an address and port, which presents a host key of its own, or a login
// to it that fails with err.
type reaching struct {
	*fakeServer
	key ssh.PublicKey
	err error
}

// dialing returns a Connector that logs in with a key of its own to the servers given, by address and port; nothing
// answers elsewhere.
func dialing(t *testing.T, servers map[string]*reaching) *Connector {
	t.Helper()
	signer := newSigner(t)
	c := NewConnector(signerFunc(func() (ssh.Signer, error) { return signer, nil }))
	c.dial = func(_ context.Context, got remote.Target, s ssh.Signer, known ssh.PublicKey) (session, ssh.PublicKey, error) {
		if s != signer || known != nil {
			t.Errorf("dialed %s with Velrod's key %v and known host key %v; want Velrod's key, and any host key", got, s == signer, known)
		}
		server, ok := servers[got.String()]
		switch {
		case !ok:
			return nil, nil, fmt.Errorf("dial tcp %s: %w", got, syscall.ECONNREFUSED)
		case server.err != nil:
			return nil, nil, server.err
		}
		return server, server.key, nil
	}
	return c
}

// at is a server at an address and port, as dialing finds it.
func at(t *testing.T, s *fakeServer) *reaching {
	return &reaching{fakeServer: s, key: newSigner(t).PublicKey()}
}

func TestDiscover(t *testing.T) {
	ctx := t.Context()
	target := remote.Target{Address: "192.168.122.254", Port: 22, User: "ops"}
	discover := func(server *reaching) (Found, error) {
		return dialing(t, map[string]*reaching{target.String(): server}).Discover(ctx, target)
	}
	unread := func(t *testing.T, err error) string {
		t.Helper()
		u, ok := errors.AsType[*UnreadError](err)
		if !ok {
			t.Fatalf("err = %v, want an *UnreadError", err)
		}
		return u.Reason
	}

	t.Run("through sudo", func(t *testing.T) {
		server := at(t, &fakeServer{access: "sudo", id: labCP, read: labOutput(t)})
		f, err := discover(server)
		if err != nil || f.Name != "Lab" || len(f.Problems) != 0 {
			t.Fatalf("Discover = %+v, %v", f, err)
		}
		want := []string{"the access check", "sudo -n bash -s with the identity command", "sudo -n bash -s with read.sh"}
		if !slices.Equal(server.ran, want) || !server.closed {
			t.Errorf("ran %q, closed %v; want %q, then the login closed", server.ran, server.closed, want)
		}
	})

	t.Run("the server Velrod logged in to", func(t *testing.T) {
		f, err := discover(at(t, &fakeServer{access: "root", id: labWorker, read: labOutput(t)}))
		if err != nil || !slices.ContainsFunc(f.Problems, func(p string) bool { return strings.HasPrefix(p, "Velrod logged in to a server other than") }) {
			t.Errorf("Discover = %v, %v; want it to say the login reached another server than the control plane", f.Problems, err)
		}
	})

	t.Run("a refused key", func(t *testing.T) {
		_, err := discover(&reaching{err: fmt.Errorf("%w: ssh: unable to authenticate", remote.ErrAuth)})
		if reason := unread(t, err); !strings.HasPrefix(reason, "The server refused Velrod's key for ops.") {
			t.Errorf("reason = %q, want the login's problem", reason)
		}
	})

	t.Run("sudo that needs a password", func(t *testing.T) {
		server := at(t, &fakeServer{access: "password"})
		_, err := discover(server)
		if reason := unread(t, err); !strings.HasPrefix(reason, "ops can't use sudo without a password.") || len(server.ran) != 1 || !server.closed {
			t.Errorf("reason %q, ran %q, closed %v; want the access problem, before reading anything", reason, server.ran, server.closed)
		}
	})

	t.Run("no machine ID", func(t *testing.T) {
		_, err := discover(at(t, &fakeServer{access: "root"}))
		if reason := unread(t, err); reason != "Velrod couldn't read the machine ID of 192.168.122.254: it printed nothing." {
			t.Errorf("reason = %q", reason)
		}
	})

	t.Run("an API server that doesn't answer", func(t *testing.T) {
		_, err := discover(at(t, &fakeServer{access: "root", id: labCP, read: remote.Output{Stdout: []byte(apiServerDown(t))}}))
		if reason := unread(t, err); reason != "Velrod couldn't read the cluster with kubectl: The connection to the server 192.168.122.254:6443 was refused - did you specify the right host or port?" {
			t.Errorf("reason = %q", reason)
		}
	})

	t.Run("Velrod's own key", func(t *testing.T) {
		c := NewConnector(signerFunc(func() (ssh.Signer, error) { return nil, errors.New("decrypt: wrong key") }))
		_, err := c.Discover(ctx, target)
		if _, unread := errors.AsType[*UnreadError](err); err == nil || unread {
			t.Errorf("err = %v, want an error of Velrod's own, not the server's", err)
		}
	})
}

func labOutput(t *testing.T) remote.Output {
	return remote.Output{Stdout: []byte(lab(t))}
}
