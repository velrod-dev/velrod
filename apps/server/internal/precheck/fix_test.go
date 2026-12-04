package precheck

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/darseen/velrod/apps/server/internal/clusters"
	"github.com/darseen/velrod/apps/server/internal/nodes"
	"github.com/darseen/velrod/apps/server/internal/remote"
)

// fakeServer plays a node: it answers the fixer's own commands, records the ones it runs as root, and restarts.
type fakeServer struct {
	mu   sync.Mutex
	root bool
	// fail maps a command to the status it exits with
	fail map[string]int
	// output maps a command to what it prints
	output map[string]string
	ran    []string
	boot   int
	// After a restart, the old boot goes on answering for a dial, then the server is down for a few
	stale, down int
	// synced answers whether the clock is synchronized, a value a time, the last one from then on
	synced  []string
	dialErr error
	dials   int
}

// wrapped is how the fixer runs cmd as root
func (s *fakeServer) wrapped(cmd string) string {
	wrapped := "bash -c " + shellQuote("exec 2>&1\n"+cmd)
	if s.root {
		return wrapped
	}
	return "sudo -n " + wrapped
}

func (s *fakeServer) dial(context.Context, remote.Target, ssh.Signer, ssh.PublicKey) (session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dials++
	switch {
	case s.dialErr != nil:
		return nil, s.dialErr
	case s.stale > 0:
		s.stale--
		return &fakeSession{s, s.boot - 1}, nil
	case s.down > 0:
		s.down--
		return nil, fmt.Errorf("%w: connection refused", remote.ErrUnreachable)
	}
	return &fakeSession{s, s.boot}, nil
}

type fakeSession struct {
	s    *fakeServer
	boot int
}

func (f *fakeSession) Close() error { return nil }

func (f *fakeSession) Run(_ context.Context, cmd string, _ io.Reader) (remote.Output, error) {
	s := f.s
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.HasPrefix(cmd, "sh -c "):
		if s.root {
			return remote.Output{Stdout: []byte("root\n")}, nil
		}
		return remote.Output{Stdout: []byte("sudo\n")}, nil
	case cmd == "cat /proc/sys/kernel/random/boot_id":
		return remote.Output{Stdout: fmt.Appendf(nil, "boot-%d\n", f.boot)}, nil
	case cmd == "timedatectl show -p NTPSynchronized --value":
		answer := s.synced[0]
		if len(s.synced) > 1 {
			s.synced = s.synced[1:]
		}
		return remote.Output{Stdout: []byte(answer + "\n")}, nil
	case cmd == s.wrapped("systemctl reboot"):
		s.ran = append(s.ran, "systemctl reboot")
		s.boot++
		s.stale, s.down = 1, 2
		return remote.Output{}, io.EOF
	}
	for _, c := range s.commands() {
		if cmd == s.wrapped(c) {
			s.ran = append(s.ran, c)
			return remote.Output{Stdout: []byte(s.output[c]), ExitCode: s.fail[c]}, nil
		}
	}
	s.ran = append(s.ran, "unexpected: "+cmd)
	return remote.Output{ExitCode: 127}, nil
}

// commands are every command the test's fixes hold
func (s *fakeServer) commands() []string {
	return []string{"dpkg --configure -a", "swapoff -a", "sed -i x /etc/fstab", "timedatectl set-ntp true", "systemd-machine-id-setup", "hostnamectl set-hostname 'w'"}
}

type logged struct {
	node    uuid.UUID
	level   Level
	message string
}

func runFixes(t *testing.T, s *fakeServer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix) []logged {
	t.Helper()
	var mu sync.Mutex
	var log []logged
	f := fixer{dial: s.dial, log: func(n uuid.UUID, l Level, m string) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, logged{n, l, m})
	}, every: time.Millisecond}
	f.apply(t.Context(), c, known, fixes)
	return log
}

func messages(log []logged) string {
	var out []string
	for _, l := range log {
		out = append(out, string(l.level)+" "+l.message)
	}
	return strings.Join(out, "\n")
}

func TestApplyFixes(t *testing.T) {
	w := nodes.Node{ID: uuid.New(), Name: "w", Address: "10.0.0.2", SSHPort: 22, SSHUser: "ops"}
	c := clusters.Cluster{Nodes: []nodes.Node{w}}
	known := map[uuid.UUID]ssh.PublicKey{w.ID: newSigner(t).PublicKey()}
	identity := RunFix{w.ID, "identity", "Unique identity", Fix{Summary: "Renews it, then restarts.", Commands: []string{"systemd-machine-id-setup", "hostnamectl set-hostname 'w'"}, Restart: true}}
	packages := RunFix{w.ID, "packages", "Package manager", Fix{Summary: "Finishes it.", Commands: []string{"dpkg --configure -a"}}}
	swap := RunFix{w.ID, "swap", "Swap", Fix{Summary: "Turns it off.", Commands: []string{"swapoff -a", "sed -i x /etc/fstab"}}}
	clock := RunFix{w.ID, "clock", "Clock", Fix{Summary: "Turns time sync on.", Commands: []string{"timedatectl set-ntp true"}}}

	t.Run("in order, with the restart last, then waits", func(t *testing.T) {
		s := &fakeServer{synced: []string{"no", "no", "yes"}, output: map[string]string{"dpkg --configure -a": "Setting up hello (2.10-5) ...\r\n\n"}}
		log := runFixes(t, s, c, known, []RunFix{identity, packages, swap, clock})
		want := []string{"dpkg --configure -a", "swapoff -a", "sed -i x /etc/fstab", "timedatectl set-ntp true",
			"systemd-machine-id-setup", "hostnamectl set-hostname 'w'", "systemctl reboot"}
		if !slices.Equal(s.ran, want) {
			t.Errorf("ran %q, want %q", s.ran, want)
		}
		got := messages(log)
		for _, line := range []string{
			"info Connecting to 10.0.0.2 on port 22 as ops, to run 4 fixes.",
			"info Fixing Package manager. Finishes it.\ninfo # dpkg --configure -a\ninfo   Setting up hello (2.10-5) ...\nsuccess Ran the fix for Package manager.",
			"info Restarting the server.",
			"success The server is back, after 0 seconds.",
			"info Waiting for the clock to synchronize with a time server.\nsuccess The clock is synchronized.",
		} {
			if !strings.Contains(got, line) {
				t.Errorf("log lacks %q:\n%s", line, got)
			}
		}
		// The old boot answering, then two refused dials, before the restarted one
		if s.dials != 5 {
			t.Errorf("dials = %d, want 5", s.dials)
		}
		for _, l := range log {
			if l.node != w.ID {
				t.Errorf("line %q isn't the node's", l.message)
			}
		}
	})

	t.Run("a failed command stops its fix, and no other", func(t *testing.T) {
		s := &fakeServer{root: true, synced: []string{"yes"}, fail: map[string]int{"swapoff -a": 1, "systemd-machine-id-setup": 1},
			output: map[string]string{"swapoff -a": "swapoff: /swapfile: Device or resource busy"}}
		log := runFixes(t, s, c, known, []RunFix{swap, packages, identity})
		// Without the sed after swapoff, the hostname after the machine ID, or a restart
		if want := []string{"swapoff -a", "dpkg --configure -a", "systemd-machine-id-setup"}; !slices.Equal(s.ran, want) {
			t.Errorf("ran %q, want %q", s.ran, want)
		}
		got := messages(log)
		for _, line := range []string{
			"info   swapoff: /swapfile: Device or resource busy\nerror The fix for Swap stopped: the command exited with status 1.",
			"success Ran the fix for Package manager.",
			"error The fix for Unique identity stopped: the command exited with status 1.",
		} {
			if !strings.Contains(got, line) {
				t.Errorf("log lacks %q:\n%s", line, got)
			}
		}
		if strings.Contains(got, "Restarting") || strings.Contains(got, "clock") {
			t.Errorf("it restarted or waited after the failed fix:\n%s", got)
		}
	})

	t.Run("only on a server it knows", func(t *testing.T) {
		s := &fakeServer{}
		log := runFixes(t, s, c, nil, []RunFix{swap})
		if s.dials != 0 || len(log) != 1 || log[0].level != LevelError || !strings.Contains(log[0].message, "no host key recorded") {
			t.Errorf("dials = %d, log:\n%s", s.dials, messages(log))
		}
	})

	t.Run("not when it can't log in", func(t *testing.T) {
		s := &fakeServer{dialErr: fmt.Errorf("%w: connection refused", remote.ErrUnreachable)}
		log := runFixes(t, s, c, known, []RunFix{swap})
		if len(s.ran) != 0 || !strings.Contains(messages(log), "error The fixes didn't run: ") {
			t.Errorf("ran %q, log:\n%s", s.ran, messages(log))
		}
	})

	t.Run("not on a removed node", func(t *testing.T) {
		gone := RunFix{uuid.New(), "swap", "Swap", swap.Fix}
		s := &fakeServer{}
		log := runFixes(t, s, c, known, []RunFix{gone})
		if s.dials != 0 || len(log) != 1 || log[0].node != uuid.Nil || log[0].message != "Left out 1 fix for nodes removed from the cluster." {
			t.Errorf("dials = %d, log:\n%s", s.dials, messages(log))
		}
	})
}

func TestLogOutputKeepsTheLastLines(t *testing.T) {
	var lines []string
	for i := range maxOutputLines + 5 {
		lines = append(lines, fmt.Sprintf("line %d  ", i+1))
	}
	var got []string
	logOutput(func(_ Level, m string) { got = append(got, m) }, []byte(strings.Join(lines, "\n")+"\n"))
	if len(got) != maxOutputLines+1 || got[0] != "  (5 lines of output left out)" || got[1] != "  line 6" || got[len(got)-1] != fmt.Sprintf("  line %d", maxOutputLines+5) {
		t.Errorf("logged %q", got)
	}
	got = nil
	logOutput(func(_ Level, m string) { got = append(got, m) }, []byte("\n \n"))
	if len(got) != 0 {
		t.Errorf("blank output logged %q", got)
	}
}
