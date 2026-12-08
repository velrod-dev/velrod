package connect

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"strings"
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

// controlPlane answers the root access check with access, as "root", "sudo" or "password", and read.sh with out.
type controlPlane struct {
	access string
	out    string
	ran    []string
	closed bool
}

func (c *controlPlane) Run(_ context.Context, cmd string, _ io.Reader) (remote.Output, error) {
	c.ran = append(c.ran, cmd)
	if strings.HasPrefix(cmd, "sh -c ") {
		return remote.Output{Stdout: []byte(c.access + "\n")}, nil
	}
	return remote.Output{Stdout: []byte(c.out)}, nil
}

func (c *controlPlane) Close() error {
	c.closed = true
	return nil
}

func TestDiscover(t *testing.T) {
	ctx := t.Context()
	target := remote.Target{Address: "192.168.122.254", Port: 22, User: "ops"}
	connector := func(server *controlPlane, dialErr error) *Connector {
		signer := newSigner(t)
		c := NewConnector(signerFunc(func() (ssh.Signer, error) { return signer, nil }))
		c.dial = func(_ context.Context, got remote.Target, s ssh.Signer, known ssh.PublicKey) (session, error) {
			if got != target || s != signer || known != nil {
				t.Errorf("dialed %+v with signer %v and known key %v", got, s == signer, known)
			}
			if dialErr != nil {
				return nil, dialErr
			}
			return server, nil
		}
		return c
	}

	t.Run("through sudo", func(t *testing.T) {
		server := &controlPlane{access: "sudo", out: lab(t)}
		f, err := connector(server, nil).Discover(ctx, target)
		if err != nil || f.Name != "Lab" || len(f.Problems) != 0 {
			t.Fatalf("Discover = %+v, %v", f, err)
		}
		if len(server.ran) != 2 || server.ran[1] != "sudo -n bash -s" || !server.closed {
			t.Errorf("ran %q, closed %v; want the access check, then read.sh through sudo", server.ran, server.closed)
		}
	})

	t.Run("a refused key", func(t *testing.T) {
		_, err := connector(nil, fmt.Errorf("%w: ssh: unable to authenticate", remote.ErrAuth)).Discover(ctx, target)
		unread, ok := errors.AsType[*UnreadError](err)
		if !ok || !strings.HasPrefix(unread.Reason, "The server refused Velrod's key for ops.") {
			t.Errorf("err = %v, want the login's problem", err)
		}
	})

	t.Run("sudo that needs a password", func(t *testing.T) {
		server := &controlPlane{access: "password"}
		_, err := connector(server, nil).Discover(ctx, target)
		unread, ok := errors.AsType[*UnreadError](err)
		if !ok || !strings.HasPrefix(unread.Reason, "ops can't use sudo without a password.") || len(server.ran) != 1 {
			t.Errorf("err = %v, ran %q; want the access problem, before reading anything", err, server.ran)
		}
	})

	t.Run("an API server that doesn't answer", func(t *testing.T) {
		before, rest, _ := strings.Cut(lab(t), "=== version 0\n")
		_, after, _ := strings.Cut(rest, "=== kubeadm-config")
		server := &controlPlane{access: "root", out: before + "=== version 1\nThe connection to the server 192.168.122.254:6443 was refused - did you specify the right host or port?\n=== kubeadm-config" + after}
		_, err := connector(server, nil).Discover(ctx, target)
		unread, ok := errors.AsType[*UnreadError](err)
		if !ok || unread.Reason != "Velrod couldn't read the cluster with kubectl: The connection to the server 192.168.122.254:6443 was refused - did you specify the right host or port?" {
			t.Errorf("err = %v", err)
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
