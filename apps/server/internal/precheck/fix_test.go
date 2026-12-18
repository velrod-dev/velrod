package precheck

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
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
	// hostKey is the key the SSH server presents, if the test gives it one, and pubFiles what /etc/ssh's .pub files hold.
	// ssh-keygen -A puts newFiles there, and reloading the SSH server has it present newKey.
	hostKey, newKey    ssh.PublicKey
	pubFiles, newFiles string
}

// wrapped is how the fixer runs cmd as root
func (s *fakeServer) wrapped(cmd string) string {
	wrapped := "bash -c " + remote.Quote("exec 2>&1\n"+cmd)
	if s.root {
		return wrapped
	}
	return "sudo -n " + wrapped
}

func (s *fakeServer) dial(_ context.Context, _ remote.Target, _ ssh.Signer, known ssh.PublicKey) (session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dials++
	switch {
	case s.dialErr != nil:
		return nil, s.dialErr
	case s.hostKey != nil && known != nil && !sameKey(s.hostKey, known):
		return nil, &remote.HostKeyError{Want: known, Got: s.hostKey}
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
	case cmd == "cat /etc/ssh/ssh_host_*_key.pub":
		return remote.Output{Stdout: []byte(s.pubFiles)}, nil
	case cmd == s.wrapped("systemctl reboot"):
		s.ran = append(s.ran, "systemctl reboot")
		s.boot++
		s.stale, s.down = 1, 2
		return remote.Output{}, io.EOF
	}
	for _, c := range s.commands() {
		if cmd == s.wrapped(c) {
			s.ran = append(s.ran, c)
			switch {
			case s.fail[c] != 0:
			case c == "ssh-keygen -A":
				s.pubFiles = s.newFiles
			case c == "systemctl try-reload-or-restart ssh.service":
				s.hostKey = s.newKey
			}
			return remote.Output{Stdout: []byte(s.output[c]), ExitCode: s.fail[c]}, nil
		}
	}
	s.ran = append(s.ran, "unexpected: "+cmd)
	return remote.Output{ExitCode: 127}, nil
}

// commands are every command the test's fixes hold
func (s *fakeServer) commands() []string {
	return []string{"dpkg --configure -a", "swapoff -a", "sed -i x /etc/fstab", "timedatectl set-ntp true", "systemd-machine-id-setup", "hostnamectl set-hostname 'w'",
		"rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub", "ssh-keygen -A", "systemctl try-reload-or-restart ssh.service"}
}

type logged struct {
	node    uuid.UUID
	level   Level
	message string
}

func runFixes(t *testing.T, s *fakeServer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix) []logged {
	t.Helper()
	log, _ := runFixesRenewing(t, s, c, known, fixes)
	return log
}

// runFixesRenewing runs the fixes, and returns what they did too.
func runFixesRenewing(t *testing.T, s *fakeServer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix) ([]logged, Applied) {
	t.Helper()
	var mu sync.Mutex
	var log []logged
	f := fixer{dial: s.dial, log: func(n uuid.UUID, l Level, m string) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, logged{n, l, m})
	}, every: time.Millisecond}
	return log, f.apply(t.Context(), c, known, fixes)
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
	identity := RunFix{NodeID: w.ID, Check: "identity", Title: "Unique identity", Fix: Fix{Summary: "Renews it, then restarts.", Commands: []string{"systemd-machine-id-setup", "hostnamectl set-hostname 'w'"}, Restart: true}}
	packages := RunFix{NodeID: w.ID, Check: "packages", Title: "Package manager", Fix: Fix{Summary: "Finishes it.", Commands: []string{"dpkg --configure -a"}}}
	swap := RunFix{NodeID: w.ID, Check: "swap", Title: "Swap", Fix: Fix{Summary: "Turns it off.", Commands: []string{"swapoff -a", "sed -i x /etc/fstab"}}}
	clock := RunFix{NodeID: w.ID, Check: "clock", Title: "Clock", Fix: Fix{Summary: "Turns time sync on.", Commands: []string{"timedatectl set-ntp true"}}}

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
		gone := RunFix{NodeID: uuid.New(), Check: "swap", Title: "Swap", Fix: swap.Fix}
		s := &fakeServer{}
		log := runFixes(t, s, c, known, []RunFix{gone})
		if s.dials != 0 || len(log) != 1 || log[0].node != uuid.Nil || log[0].message != "Left out 1 fix for nodes removed from the cluster." {
			t.Errorf("dials = %d, log:\n%s", s.dials, messages(log))
		}
	})
}

func TestApplyFixesRecordsNewHostKeys(t *testing.T) {
	w := nodes.Node{ID: uuid.New(), Name: "w", Address: "10.0.0.2", SSHPort: 22, SSHUser: "ops"}
	c := clusters.Cluster{Nodes: []nodes.Node{w}}
	oldEd, newEd := newSigner(t).PublicKey(), newSigner(t).PublicKey()
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	newECDSA, err := ssh.NewPublicKey(&ecdsaKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	known := map[uuid.UUID]ssh.PublicKey{w.ID: oldEd}
	hostKeys := RunFix{NodeID: w.ID, Check: HostKeysCheck, Title: "SSH host keys", Fix: Fix{Summary: "Makes new ones.",
		Commands: []string{"rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub", "ssh-keygen -A", "systemctl try-reload-or-restart ssh.service"}}}
	identity := RunFix{NodeID: w.ID, Check: "identity", Title: "Unique identity", Fix: Fix{Summary: "Renews it, then restarts.", Commands: []string{"systemd-machine-id-setup"}, Restart: true}}
	// What a cloned server's .pub files hold before and after, an ECDSA key first and a type Velrod doesn't know among them
	server := func() *fakeServer {
		return &fakeServer{root: true, synced: []string{"yes"}, hostKey: oldEd, newKey: newEd,
			pubFiles: authorizedKey(oldEd) + " root@template\n",
			newFiles: authorizedKey(newECDSA) + " root@w\nmldsa44-ed25519 AAAAUNKNOWN root@w\n" + authorizedKey(newEd) + " root@w\n"}
	}

	t.Run("the new key of the type it knew, confirmed by a login, and used after a restart", func(t *testing.T) {
		s := server()
		log, applied := runFixesRenewing(t, s, c, known, []RunFix{identity, hostKeys})
		renewed := applied.Renewed
		if !sameKey(renewed[w.ID], newEd) || len(renewed) != 1 {
			t.Errorf("renewed = %v, want the new ed25519 key", renewed)
		}
		got := messages(log)
		for _, line := range []string{
			"success The server's new host key is " + ssh.FingerprintSHA256(newEd) + ", which Velrod recognizes it by from now on. Logged in with it.",
			"success The server is back",
		} {
			if !strings.Contains(got, line) {
				t.Errorf("log lacks %q:\n%s", line, got)
			}
		}
	})

	t.Run("recorded even when the SSH server didn't reload", func(t *testing.T) {
		s := server()
		s.fail = map[string]int{"systemctl try-reload-or-restart ssh.service": 1}
		log, applied := runFixesRenewing(t, s, c, known, []RunFix{hostKeys})
		renewed := applied.Renewed
		if !sameKey(renewed[w.ID], newEd) {
			t.Errorf("renewed = %v, want the new key", renewed)
		}
		if got := messages(log); !strings.Contains(got, "warning The server's new host key is "+ssh.FingerprintSHA256(newEd)+
			", which Velrod recognizes it by from now on, but its SSH server still uses the old ones. Restart it") {
			t.Errorf("log lacks the warning:\n%s", got)
		}
	})

	t.Run("recorded when a bug stops another node's fixes", func(t *testing.T) {
		s := server()
		b := nodes.Node{ID: uuid.New(), Name: "b", Address: "10.0.0.3", SSHPort: 22, SSHUser: "ops"}
		var mu sync.Mutex
		var log []logged
		f := fixer{dial: func(ctx context.Context, target remote.Target, signer ssh.Signer, key ssh.PublicKey) (session, error) {
			if target.Address == b.Address {
				var conn session
				conn.Close()
			}
			return s.dial(ctx, target, signer, key)
		}, log: func(n uuid.UUID, l Level, m string) {
			mu.Lock()
			defer mu.Unlock()
			log = append(log, logged{n, l, m})
		}, every: time.Millisecond}
		both := clusters.Cluster{Nodes: []nodes.Node{w, b}}
		bKnown := map[uuid.UUID]ssh.PublicKey{w.ID: oldEd, b.ID: newSigner(t).PublicKey()}
		packages := RunFix{NodeID: b.ID, Check: "packages", Title: "Package manager", Fix: Fix{Summary: "Finishes it.", Commands: []string{"dpkg --configure -a"}}}
		applied := f.apply(t.Context(), both, bKnown, []RunFix{hostKeys, packages})
		if !sameKey(applied.Renewed[w.ID], newEd) || !slices.Equal(applied.Done, []int{0}) {
			t.Errorf("applied = %+v", applied)
		}
		if got := messages(log); !strings.Contains(got, "error A bug stopped the fixes on a node (runtime error: invalid memory address or nil pointer dereference), so what they ran there isn't recorded.") {
			t.Errorf("log:\n%s", got)
		}
	})

	t.Run("recorded when the server comes back from its restart with another key", func(t *testing.T) {
		s := server()
		other := newSigner(t).PublicKey()
		var mu sync.Mutex
		var log []logged
		f := fixer{dial: func(ctx context.Context, target remote.Target, signer ssh.Signer, key ssh.PublicKey) (session, error) {
			// A first boot service, like cloud-init's, makes the keys over again
			s.mu.Lock()
			if s.boot > 0 {
				s.hostKey = other
			}
			s.mu.Unlock()
			return s.dial(ctx, target, signer, key)
		}, log: func(n uuid.UUID, l Level, m string) {
			mu.Lock()
			defer mu.Unlock()
			log = append(log, logged{n, l, m})
		}, every: time.Millisecond}
		applied := f.apply(t.Context(), c, known, []RunFix{identity, hostKeys})
		// Both ran, and the host keys' fix is done, but not the identity's, whose restart didn't bring the node back
		if !sameKey(applied.Renewed[w.ID], newEd) || !slices.Equal(applied.Ran, []int{0, 1}) || !slices.Equal(applied.Done, []int{1}) {
			t.Errorf("applied = %+v", applied)
		}
		got := messages(log)
		if !strings.Contains(got, "error The server came back with a different host key, so Velrod stopped") || strings.Contains(got, "A bug stopped") {
			t.Errorf("log:\n%s", got)
		}
	})

	t.Run("nothing when the keys didn't change", func(t *testing.T) {
		s := server()
		s.fail = map[string]int{"rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub": 1}
		log, applied := runFixesRenewing(t, s, c, known, []RunFix{hostKeys})
		renewed := applied.Renewed
		if len(renewed) != 0 || strings.Contains(messages(log), "new host key") {
			t.Errorf("renewed = %v, log:\n%s", renewed, messages(log))
		}
	})

	t.Run("an error when it can't read them", func(t *testing.T) {
		s := server()
		s.newFiles = ""
		log, applied := runFixesRenewing(t, s, c, known, []RunFix{hostKeys})
		renewed := applied.Renewed
		if len(renewed) != 0 || !strings.Contains(messages(log), "error Velrod couldn't read the server's SSH host keys in /etc/ssh") {
			t.Errorf("renewed = %v, log:\n%s", renewed, messages(log))
		}
	})
}

func TestUndoFixes(t *testing.T) {
	w := nodes.Node{ID: uuid.New(), Name: "w", Address: "10.0.0.2", SSHPort: 22, SSHUser: "ops"}
	c := clusters.Cluster{Nodes: []nodes.Node{w}}
	known := map[uuid.UUID]ssh.PublicKey{w.ID: newSigner(t).PublicKey()}
	// Undo commands, given as fixes: the identity's restarts the server, the swap's fails part way
	identity := RunFix{NodeID: w.ID, Check: "identity", Title: "Unique identity", Fix: Fix{Commands: []string{"systemd-machine-id-setup"}, Restart: true}}
	swap := RunFix{NodeID: w.ID, Check: "swap", Title: "Swap", Fix: Fix{Commands: []string{"swapoff -a", "sed -i x /etc/fstab"}}}
	clock := RunFix{NodeID: w.ID, Check: "clock", Title: "Clock", Fix: Fix{Commands: []string{"timedatectl set-ntp true"}}}
	s := &fakeServer{synced: []string{"no"}, fail: map[string]int{"sed -i x /etc/fstab": 1}}
	var mu sync.Mutex
	var log []logged
	f := fixer{dial: s.dial, every: time.Millisecond, undo: true, log: func(n uuid.UUID, l Level, m string) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, logged{n, l, m})
	}}
	applied := f.apply(t.Context(), c, known, []RunFix{identity, swap, clock})
	// All three ran; the identity's is done once the server is back, and the swap's isn't
	if !slices.Equal(applied.Ran, []int{0, 1, 2}) || !slices.Equal(applied.Done, []int{0, 2}) {
		t.Errorf("ran %v, done %v", applied.Ran, applied.Done)
	}
	got := messages(log)
	for _, line := range []string{
		"info Connecting to 10.0.0.2 on port 22 as ops, to undo 3 fixes.",
		"info Undoing the fix for Swap.",
		"error Undoing the fix for Swap stopped: the command exited with status 1.",
		"success Undid the fix for Clock.",
		"success The server is back",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("log lacks %q:\n%s", line, got)
		}
	}
	// Undoing turns time sync off, if anything, so it doesn't wait for the clock
	if strings.Contains(got, "Waiting for the clock") {
		t.Errorf("it waited for the clock:\n%s", got)
	}

	// A server it can't log in to undoes nothing
	s = &fakeServer{dialErr: fmt.Errorf("%w: connection refused", remote.ErrUnreachable)}
	f.dial = s.dial
	if applied := f.apply(t.Context(), c, known, []RunFix{clock}); len(applied.Ran) != 0 || len(applied.Done) != 0 {
		t.Errorf("unreachable: %+v", applied)
	}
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
