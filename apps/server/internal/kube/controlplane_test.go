package kube

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

type fakeKeys struct{ signer ssh.Signer }

func (k fakeKeys) Signer(context.Context) (ssh.Signer, error) { return k.signer, nil }

// fakeLogin answers id -u as the user it's logged in as
type fakeLogin struct{ uid string }

func (f fakeLogin) Run(_ context.Context, cmd string, _ io.Reader) (remote.Output, error) {
	if cmd != "id -u" {
		return remote.Output{ExitCode: 127}, nil
	}
	return remote.Output{Stdout: []byte(f.uid + "\n")}, nil
}

func (fakeLogin) Stream(context.Context, string, io.Reader, io.Writer) (remote.Output, error) {
	return remote.Output{}, errors.ErrUnsupported
}

func (fakeLogin) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("none")
}
func (fakeLogin) Close() error { return nil }

func TestLogIn(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	cp := nodes.Node{ID: uuid.New(), Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.0.2.10", SSHPort: 22, SSHUser: "root"}
	worker := nodes.Node{ID: uuid.New(), Role: nodes.RoleWorker, Name: "worker-1"}
	lab := clusters.Cluster{ID: uuid.New(), Nodes: []nodes.Node{cp, worker}}

	planes := func(hostKeys map[uuid.UUID]ssh.PublicKey, dialErr error, dialed *remote.Target) *ControlPlanes {
		return &ControlPlanes{keys: fakeKeys{signer},
			hostKeys: func(context.Context, uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) { return hostKeys, nil },
			dial: func(_ context.Context, t remote.Target, _ ssh.Signer, known ssh.PublicKey) (remote.Login, error) {
				*dialed = t
				if want := hostKeys[cp.ID]; want == nil || !bytes.Equal(known.Marshal(), want.Marshal()) {
					return nil, errors.New("trusted another host key")
				}
				return fakeLogin{uid: "0"}, dialErr
			}}
	}
	recorded := map[uuid.UUID]ssh.PublicKey{cp.ID: signer.PublicKey()}
	var dialed remote.Target

	login, err := planes(recorded, nil, &dialed).LogIn(t.Context(), lab)
	if err != nil || login == nil || dialed.Address != "192.0.2.10" || dialed.User != "root" {
		t.Fatalf("LogIn = %v, %v, dialed %+v", login, err, dialed)
	}

	for _, c := range []struct {
		name     string
		cluster  clusters.Cluster
		hostKeys map[uuid.UUID]ssh.PublicKey
		dialErr  error
		want     string
	}{
		{"no control plane", clusters.Cluster{Nodes: []nodes.Node{worker}}, recorded, nil, "no control plane"},
		{"no host key", lab, map[uuid.UUID]ssh.PublicKey{}, nil, "no host key recorded for cp-1"},
		{"refused", lab, recorded, remote.ErrAuth, "Velrod couldn't log in to cp-1, the control plane: The server refused Velrod's key for root."},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := planes(c.hostKeys, c.dialErr, &dialed).LogIn(t.Context(), c.cluster)
			loginErr, ok := errors.AsType[*LoginError](err)
			if !ok || !strings.Contains(loginErr.Reason, c.want) {
				t.Errorf("err = %v, want a *LoginError saying %q", err, c.want)
			}
		})
	}
}
