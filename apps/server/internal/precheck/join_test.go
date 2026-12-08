package precheck

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"os/exec"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// localRunner runs commands with bash on this machine, as the node's SSH server would.
type localRunner struct{}

func (localRunner) Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	c := exec.CommandContext(ctx, "bash", "-c", cmd)
	c.Stdin = stdin
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	out := remote.Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		out.ExitCode, err = exitErr.ExitCode(), nil
	}
	return out, err
}

// cannedRunner answers every command with out, and keeps the commands it was given.
type cannedRunner struct {
	out   remote.Output
	err   error
	cmds  []string
	stdin []string
}

func (r *cannedRunner) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	r.cmds = append(r.cmds, cmd)
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		r.stdin = append(r.stdin, string(b))
	}
	return r.out, r.err
}

func TestParseCluster(t *testing.T) {
	view, err := parseCluster([]byte("https://192.168.122.254:6443\ncp-1 True\nworker-1 False\nworker-2 \n"))
	if err != nil {
		t.Fatal(err)
	}
	if view.endpoint != "192.168.122.254:6443" {
		t.Errorf("endpoint = %q", view.endpoint)
	}
	// A Node without a Ready condition yet isn't Ready
	if want := map[string]bool{"cp-1": true, "worker-1": false, "worker-2": false}; !maps.Equal(view.nodes, want) {
		t.Errorf("nodes = %v, want %v", view.nodes, want)
	}

	for server, want := range map[string]string{"https://k8s.example.com": "k8s.example.com:443", "https://[fd00::1]:6443": "[fd00::1]:6443"} {
		if view, err := parseCluster([]byte(server + "\n")); err != nil || view.endpoint != want {
			t.Errorf("%s: endpoint %q, %v; want %q", server, view.endpoint, err, want)
		}
	}
	for _, out := range []string{"", "\n", "http://10.0.0.1:6443\n", "https://:6443\n"} {
		if _, err := parseCluster([]byte(out)); err == nil {
			t.Errorf("%q: no error", out)
		}
	}
}

func TestReadCluster(t *testing.T) {
	r := &cannedRunner{out: remote.Output{Stdout: []byte("https://10.0.0.1:6443\ncp-1 True\n")}}
	view, err := readCluster(t.Context(), r, false)
	if err != nil || view.endpoint != "10.0.0.1:6443" || !view.nodes["cp-1"] {
		t.Fatalf("readCluster = %+v, %v", view, err)
	}
	if r.cmds[0] != "sudo -n bash -s" || r.stdin[0] != readClusterScript {
		t.Errorf("ran %q with %q", r.cmds[0], r.stdin[0])
	}

	// kubectl logs what it tried before saying what went wrong, last
	r = &cannedRunner{out: remote.Output{ExitCode: 1, Stderr: []byte("E1207 memcache.go:265] couldn't get current server API group list\n" +
		"The connection to the server 10.0.0.1:6443 was refused - did you specify the right host or port?\n\n")}}
	_, err = readCluster(t.Context(), r, true)
	want := "kubectl exited with status 1: The connection to the server 10.0.0.1:6443 was refused - did you specify the right host or port?"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	if r.cmds[0] != "bash -s" {
		t.Errorf("as root, ran %q", r.cmds[0])
	}
}

func TestReadClusterScriptSyntax(t *testing.T) {
	if out, err := exec.Command("bash", "-n", "-c", readClusterScript).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestReach(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	open := l.Addr().String()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := closed.Addr().String()
	closed.Close()
	defer l.Close()

	if why, err := reach(t.Context(), localRunner{}, open); why != "" || err != nil {
		t.Errorf("listening: %q, %v", why, err)
	}
	if why, err := reach(t.Context(), localRunner{}, refused); why != "connection refused" || err != nil {
		t.Errorf("closed: %q, %v", why, err)
	}
	// The resolver's words vary with the C library, and bash's second line blames /dev/tcp instead
	if why, err := reach(t.Context(), localRunner{}, "velrod-test.invalid:6443"); why == "" || why == "invalid argument" || err != nil {
		t.Errorf("unresolvable: %q, %v", why, err)
	}

	r := &cannedRunner{out: remote.Output{ExitCode: 124}}
	if why, _ := reach(t.Context(), r, "10.0.0.1:6443"); why != "it didn't answer within 5 seconds" {
		t.Errorf("timed out: %q", why)
	}
	if want := `timeout 5 bash -c 'exec 3<>"/dev/tcp/$1/$2"' _ '10.0.0.1' '6443'`; r.cmds[0] != want {
		t.Errorf("ran %s, want %s", r.cmds[0], want)
	}
	r = &cannedRunner{err: io.EOF}
	if _, err := reach(t.Context(), r, "10.0.0.1:6443"); err != io.EOF {
		t.Errorf("broken session: %v", err)
	}
}

func TestCheckAPIServer(t *testing.T) {
	for _, c := range []struct {
		name        string
		unreachable string
		err         error
		want        Status
		message     string
	}{
		{"reached", "", nil, Passed, "Reaches the API server, at 10.0.0.1:6443, which the node joins the cluster through."},
		{"refused", "connection refused", nil, Failed, "Can't reach the API server, at 10.0.0.1:6443: connection refused. The node joins the cluster through it, " +
			"so let this server connect to 10.0.0.1 on TCP port 6443, through any firewall between them, then check again."},
		{"not tried", "", io.EOF, Failed, "Couldn't try to reach the API server, at 10.0.0.1:6443, from this server: EOF."},
	} {
		r := checkAPIServer("10.0.0.1:6443", c.unreachable, c.err)
		if r.Check != "api-server" || r.Status != c.want || r.Message != c.message || r.Fix != nil {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestCheckNodeName(t *testing.T) {
	view := clusterView{nodes: map[string]bool{"cp-1": true, "worker-1": true, "worker-2": false}}
	for _, c := range []struct {
		name    string
		want    Status
		message string
	}{
		{"worker-3", Passed, "No node in the cluster is named worker-3."},
		{"worker-1", Failed, "A node named worker-1 is in the cluster already, and Ready, so kubeadm join would refuse"},
		{"worker-2", Failed, "This server would take its place, keeping its labels and taints"},
	} {
		r := checkNodeName(view, c.name)
		if r.Check != "node-name" || r.Status != c.want || !strings.Contains(r.Message, c.message) || r.Fix != nil {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestUnreadCluster(t *testing.T) {
	results := unreadCluster(nodes.Node{Name: "cp-1"}, "worker-2", "The server refused Velrod's key for root.")
	want := []string{
		"Couldn't read the address of the API server, which the node joins the cluster through, from cp-1, the control plane. " +
			"The server refused Velrod's key for root.",
		"Couldn't read the cluster's nodes from cp-1, so Velrod can't tell whether one is named worker-2 already.",
	}
	for i, r := range results {
		if r.Status != Failed || r.Message != want[i] {
			t.Errorf("%s: %+v", r.Check, r)
		}
	}
	if results[0].Check != "api-server" || results[1].Check != "node-name" {
		t.Errorf("checks %s, %s", results[0].Check, results[1].Check)
	}
}

func TestEndSentence(t *testing.T) {
	for in, want := range map[string]string{"": "", "done": "done.", "done.": "done.", "right port?": "right port?"} {
		if got := prose.EndSentence(in); got != want {
			t.Errorf("prose.EndSentence(%q) = %q, want %q", in, got, want)
		}
	}
}
