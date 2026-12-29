package kube

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// droppable is a login as root that gives a token good until expires, until it's dropped
type droppable struct {
	access  string
	dropped bool
	closed  bool
	dialled chan string
}

func (d *droppable) Run(_ context.Context, cmd string, _ io.Reader) (remote.Output, error) {
	switch {
	case d.dropped:
		return remote.Output{}, io.EOF
	case cmd == "id -u":
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	return remote.Output{Stdout: []byte(d.access)}, nil
}

func (*droppable) Stream(context.Context, string, io.Reader, io.Writer) (remote.Output, error) {
	return remote.Output{}, errors.ErrUnsupported
}

func (d *droppable) DialContext(ctx context.Context, _, addr string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dropped := d.dropped
	d.dialled <- addr
	if dropped {
		return nil, io.EOF
	}
	here, _ := net.Pipe()
	return here, nil
}

func (d *droppable) Close() error { d.closed = true; return nil }

// A login that dropped is opened again for whatever goes through it next, a new token as well as a connection, and one
// that only a request gave up on is kept
func TestConnLogsInAgain(t *testing.T) {
	// Go reads a proxy from the environment once, for every request of a process
	t.Setenv("HTTPS_PROXY", "http://proxy.example.com:3128")
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	claims := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
	access := "=== token\nh." + claims + ".s\n=== server\nhttps://10.0.0.1:6443\n=== ca\n" + string(ca)

	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	cp := nodes.Node{ID: uuid.New(), Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.0.2.10", SSHPort: 22, SSHUser: "root"}
	var logins []*droppable
	planes := &ControlPlanes{keys: fakeKeys{signer},
		hostKeys: func(context.Context, uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) {
			return map[uuid.UUID]ssh.PublicKey{cp.ID: signer.PublicKey()}, nil
		},
		dial: func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (remote.Login, error) {
			logins = append(logins, &droppable{access: access, dialled: make(chan string, 10)})
			return logins[len(logins)-1], nil
		}}
	c, err := planes.Connect(t.Context(), clusters.Cluster{ID: uuid.New(), Name: "Lab", Nodes: []nodes.Node{cp}}, Deployer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Requests go straight to the API server, whatever proxy Velrod's server has
	asking, stop := context.WithCancel(t.Context())
	go func() { _, _ = c.Clients.CoreV1().Nodes().List(asking, metav1.ListOptions{}) }()
	if to := <-logins[0].dialled; to != "10.0.0.1:6443" {
		t.Errorf("a request went to %s", to)
	}
	stop()
	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, err := c.dial(gone, "tcp", "10.0.0.1:6443"); !errors.Is(err, context.Canceled) || len(logins) != 1 || logins[0].closed {
		t.Errorf("a request that gave up: %v, %d logins", err, len(logins))
	}
	logins[0].dropped = true
	if _, err := c.dial(t.Context(), "tcp", "10.0.0.1:6443"); err != nil || len(logins) != 2 || !logins[0].closed {
		t.Errorf("a connection: %v, %d logins", err, len(logins))
	}
	logins[1].dropped = true
	c.forget(c.access.Token)
	if token, err := c.token(t.Context()); err != nil || token == "" || len(logins) != 3 || !logins[1].closed {
		t.Errorf("a new token: %q, %v, %d logins", token, err, len(logins))
	}
	// Closed, what's still on its way doesn't open one nobody would close
	logins[2].dropped = true
	c.Close()
	if _, err := c.dial(t.Context(), "tcp", "10.0.0.1:6443"); !errors.Is(err, errClosed) || len(logins) != 3 || !logins[2].closed {
		t.Errorf("a connection once closed: %v, %d logins", err, len(logins))
	}
}
