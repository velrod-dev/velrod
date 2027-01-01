package kube

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	httpstream "k8s.io/apimachinery/pkg/util/httpstream"
	httpstreamspdy "k8s.io/apimachinery/pkg/util/httpstream/spdy"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// tunnelLogin routes dials for the fake API server address to a local test server, proving Exec never dials directly.
type tunnelLogin struct {
	access  string
	target  string
	dialled []string
}

func (l *tunnelLogin) Run(_ context.Context, cmd string, _ io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	return remote.Output{Stdout: []byte(l.access)}, nil
}

func (*tunnelLogin) Stream(context.Context, string, io.Reader, io.Writer) (remote.Output, error) {
	return remote.Output{}, errors.ErrUnsupported
}

func (l *tunnelLogin) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	l.dialled = append(l.dialled, addr)
	var d net.Dialer
	return d.DialContext(ctx, network, l.target)
}

func (*tunnelLogin) Close() error { return nil }

func TestConnExecThroughTunnel(t *testing.T) {
	var gotAuth, gotPath string
	var gotCmd []string
	upgrader := httpstreamspdy.NewResponseUpgrader()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotCmd = r.URL.Query()["command"]
		w.Header().Set(httpstream.HeaderProtocolVersion, "v4.channel.k8s.io")
		var mu sync.Mutex
		streams := map[string]httpstream.Stream{}
		ready := make(chan struct{})
		conn := upgrader.UpgradeResponse(w, r, func(s httpstream.Stream, replySent <-chan struct{}) error {
			go func() {
				<-replySent
				mu.Lock()
				streams[s.Headers().Get(corev1.StreamType)] = s
				done := streams[corev1.StreamTypeError] != nil && streams[corev1.StreamTypeStdin] != nil &&
					streams[corev1.StreamTypeStdout] != nil && streams[corev1.StreamTypeStderr] != nil
				mu.Unlock()
				if done {
					close(ready)
				}
			}()
			return nil
		})
		if conn == nil {
			return
		}
		defer conn.Close()
		<-ready
		in, _ := io.ReadAll(streams[corev1.StreamTypeStdin])
		_, _ = fmt.Fprintf(streams[corev1.StreamTypeStdout], `{"echo":%q}`, string(in))
		_, _ = io.WriteString(streams[corev1.StreamTypeStderr], "diag log\n")
		_, _ = io.WriteString(streams[corev1.StreamTypeError], `{"status":"Success"}`)
		for _, s := range streams {
			_ = s.Close()
		}
	}))
	defer srv.Close()

	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	claims := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
	token := "h." + claims + ".s"
	access := "=== token\n" + token + "\n=== server\n" + srv.URL + "\n=== ca\n" + string(ca)

	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	cp := nodes.Node{ID: uuid.New(), Role: nodes.RoleControlPlane, Name: "cp-1", Address: "192.0.2.10", SSHPort: 22, SSHUser: "root"}
	login := &tunnelLogin{access: access, target: srv.Listener.Addr().String()}
	planes := &ControlPlanes{
		keys: fakeKeys{signer},
		hostKeys: func(context.Context, uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) {
			return map[uuid.UUID]ssh.PublicKey{cp.ID: signer.PublicKey()}, nil
		},
		dial: func(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (remote.Login, error) {
			return login, nil
		},
	}
	c, err := planes.Connect(t.Context(), clusters.Cluster{ID: uuid.New(), Name: "Lab", Nodes: []nodes.Node{cp}}, Deployer)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var stdout, stderr bytes.Buffer
	err = c.Exec(t.Context(), "acme-production", "uploads-0", "uploads", []string{"/garage", "json-api", "ImportKey", "-"},
		strings.NewReader(`{"ok":true}`), &stdout, &stderr)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if gotAuth != "Bearer "+token {
		t.Errorf("Authorization = %q, want Bearer token", gotAuth)
	}
	if gotPath != "/api/v1/namespaces/acme-production/pods/uploads-0/exec" {
		t.Errorf("path = %q", gotPath)
	}
	if strings.Join(gotCmd, " ") != "/garage json-api ImportKey -" {
		t.Errorf("command = %v", gotCmd)
	}
	if stdout.String() != `{"echo":"{\"ok\":true}"}` {
		t.Errorf("stdout = %q", stdout.String())
	}
	if stderr.String() != "diag log\n" {
		t.Errorf("stderr = %q", stderr.String())
	}
	if len(login.dialled) == 0 {
		t.Error("expected Exec to dial through the SSH login")
	}
}
