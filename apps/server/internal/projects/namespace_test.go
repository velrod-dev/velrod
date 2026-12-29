package projects

import (
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var (
	testProject = Project{ID: uuid.MustParse("01a294e5-e3bc-7e21-a325-412d8105d661"), Name: "Acme Store"}
	testEnv     = Environment{ID: uuid.MustParse("01a294e5-e3bd-75b4-898b-89e9c23170a2"), Name: Production, Namespace: "acme-store-production"}
)

func TestNamespaceManifest(t *testing.T) {
	got, err := namespaceManifest(testProject, testEnv)
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/namespace.yaml"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the manifest differs from %s; run go test -update if that's meant:\n%s", golden, got)
	}
}

func TestScriptsSyntax(t *testing.T) {
	for name, script := range map[string]string{
		"namespace.sh": kube.Prelude + kube.Deployer.Ensure() + namespaceScript,
		"admit.sh":     kube.Prelude + kube.Deployer.Ensure() + admitScript,
		"delete.sh":    kube.Prelude + deleteScript,
	} {
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}

// fakeLogin is a control plane's login, as root, where the script Velrod runs prints out.
type fakeLogin struct {
	out    remote.Output
	script string
	stdin  string
}

func (f *fakeLogin) Run(_ context.Context, cmd string, stdin io.Reader) (remote.Output, error) {
	if cmd == "id -u" {
		return remote.Output{Stdout: []byte("0\n")}, nil
	}
	f.script = cmd
	if stdin != nil {
		in, _ := io.ReadAll(stdin)
		f.stdin = string(in)
	}
	return f.out, nil
}

func (*fakeLogin) Stream(context.Context, string, io.Reader, io.Writer) (remote.Output, error) {
	return remote.Output{}, errors.ErrUnsupported
}

func (f *fakeLogin) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("no connections")
}

func (f *fakeLogin) Close() error { return nil }

func namespacesWith(login *fakeLogin, loginErr error) *Namespaces {
	return &Namespaces{logIn: func(ctx context.Context, _ clusters.Cluster) (*remote.RootLogin, error) {
		if loginErr != nil {
			return nil, loginErr
		}
		return remote.NewRootLogin(ctx, login, "root")
	}}
}

func TestPrepare(t *testing.T) {
	cl := clusters.Cluster{Name: "Lab"}
	for _, c := range []struct {
		name         string
		out          remote.Output
		loginErr     error
		want         error
		wantLoggedIn bool
		wantReason   string
	}{
		{name: "made", out: remote.Output{Stdout: []byte("=== ready\n")}},
		{name: "another's", out: remote.Output{Stdout: []byte("=== taken\n")}, want: ErrNamespaceExists},
		{name: "refused", out: remote.Output{ExitCode: 1, Stderr: []byte("error: namespaces \"acme\" is forbidden\n")},
			wantLoggedIn: true, wantReason: `Velrod couldn't make the namespace acme-store-production on Lab: error: namespaces "acme" is forbidden.`},
		{name: "said nothing", wantLoggedIn: true, wantReason: "Velrod couldn't tell whether it made the namespace acme-store-production on Lab."},
		{name: "no login", loginErr: &kube.LoginError{Reason: "Velrod couldn't log in to cp-1."}, wantReason: "Velrod couldn't log in to cp-1."},
	} {
		t.Run(c.name, func(t *testing.T) {
			login := &fakeLogin{out: c.out}
			err := namespacesWith(login, c.loginErr).Prepare(t.Context(), cl, testProject, testEnv)
			if c.wantReason != "" {
				clusterErr, ok := errors.AsType[*ClusterError](err)
				if !ok || clusterErr.Reason != c.wantReason || clusterErr.loggedIn != c.wantLoggedIn {
					t.Fatalf("err = %#v, want the reason %q, logged in %v", err, c.wantReason, c.wantLoggedIn)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			manifest, _ := namespaceManifest(testProject, testEnv)
			if login.stdin != manifest {
				t.Errorf("stdin %q, want the namespace's manifest", login.stdin)
			}
			for _, part := range []string{"namespace='\\''acme-store-production'\\''\n", "environment=" + testEnv.ID.String() + "\n",
				"ensure_account " + kube.Deployer.Revision} {
				if !strings.Contains(login.script, part) {
					t.Errorf("the script has no %q", part)
				}
			}
		})
	}
}

func TestAdmit(t *testing.T) {
	for _, c := range []struct {
		name   string
		out    remote.Output
		there  bool
		reason string
	}{
		{name: "in", out: remote.Output{Stdout: []byte("=== ready\n")}, there: true},
		{name: "gone", out: remote.Output{Stdout: []byte("=== gone\n")}},
		{name: "refused", out: remote.Output{ExitCode: 1, Stderr: []byte("error: timed out\n")},
			reason: "Velrod couldn't get into the namespace acme-store-production on Lab: error: timed out."},
	} {
		login := &fakeLogin{out: c.out}
		there, err := namespacesWith(login, nil).Admit(t.Context(), clusters.Cluster{Name: "Lab"}, testProject, testEnv)
		if clusterErr, _ := errors.AsType[*ClusterError](err); there != c.there || (clusterErr != nil) != (c.reason != "") || clusterErr != nil && clusterErr.Reason != c.reason {
			t.Errorf("%s: there %v, %v", c.name, there, err)
		}
		// It never makes the namespace, only what lets the deployer into one
		if strings.Contains(login.stdin, "kind: Namespace\n") || !strings.Contains(login.stdin, "kind: RoleBinding\n") {
			t.Errorf("%s: stdin %q", c.name, login.stdin)
		}
	}
}

// Only a namespace of the environment's that isn't being deleted gets anything
func TestAdmitScript(t *testing.T) {
	ours := testEnv.Namespace + "/" + testEnv.ID.String()
	for found, want := range map[string]string{
		ours + "/Active":      "binding\n=== ready\n",
		ours + "/Terminating": "=== gone\n",
		"":                    "=== gone\n",
		testEnv.Namespace + "/" + uuid.NewString() + "/Active": "=== gone\n",
	} {
		// apply says on stderr, since its stdout goes nowhere, what it was given
		script := "set -eo pipefail\nk() { printf %s \"$found_\"; }\napply() { cat >&2; }\nnamespace=" + testEnv.Namespace + "\nenvironment=" + testEnv.ID.String() + "\n" + admitScript
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = append(os.Environ(), "found_="+found)
		cmd.Stdin = strings.NewReader("binding\n")
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
			t.Errorf("found %q: %v, %q, want %q", found, err, out, want)
		}
	}
}
