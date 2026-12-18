package precheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

const (
	// fixTimeout bounds the fixes of one node, a restart and the waits after it included
	fixTimeout = 10 * time.Minute
	// commandTimeout bounds one command, long enough for apt to download and install a package
	commandTimeout = 5 * time.Minute
	// restartTimeout is how long a restarted node has to come back
	restartTimeout = 5 * time.Minute
	// syncTimeout is how long to wait for the clock to synchronize, which takes seconds once time sync is on
	syncTimeout = time.Minute
	// maxOutputLines of a command's output go in the log, the last ones, since that's where errors are
	maxOutputLines = 30
)

// session is a login to a node; *remote.Client is one, and tests fake it.
type session interface {
	runner
	Close() error
}

type dialFunc func(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (session, error)

func dialSSH(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (session, error) {
	client, err := remote.Dial(ctx, t, signer, known)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// ApplyFixes runs the fixes over SSH, as root: each node's in order, and the nodes at once. A fix's commands stop at
// the first that fails, and the other fixes go on, since the checks that follow say what's still wrong. Fixes that
// restart their node go last on it; Velrod then waits for it to come back, and, after a restart or turning time sync
// on, for its clock to synchronize, so the checks see the node settled. known holds the host keys Velrod recorded:
// it only runs fixes on a node it can tell is the one that was checked. What happens goes to log.
func ApplyFixes(ctx context.Context, signer ssh.Signer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix,
	log Logger) Applied {
	return fixer{dial: dialSSH, signer: signer, log: log, every: 3 * time.Second}.apply(ctx, c, known, fixes)
}

// UndoFixes runs the fixes' undo commands as ApplyFixes runs fixes, each given as a fix whose commands are its undo
// commands, saying so in the log, and without waiting for clocks to synchronize.
func UndoFixes(ctx context.Context, signer ssh.Signer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, undo []RunFix,
	log Logger) Applied {
	return fixer{dial: dialSSH, signer: signer, log: log, every: 3 * time.Second, undo: true}.apply(ctx, c, known, undo)
}

// Applied is what running fixes did.
type Applied struct {
	// Ran are the fixes whose commands ran, even in part, and Done those whose commands all succeeded, by place in the fixes given
	Ran, Done []int
	// Renewed holds the new host keys of the nodes whose fixes made them, for Velrod to recognize them by from then on
	Renewed map[uuid.UUID]ssh.PublicKey
}

type fixer struct {
	dial   dialFunc
	signer ssh.Signer
	log    Logger
	// every is how often to look again while waiting for a node to restart, or its clock to synchronize
	every time.Duration
	// undo is whether the fixes undo earlier ones
	undo bool
}

// indexedFix is a fix and its place in the fixes given.
type indexedFix struct {
	RunFix
	at int
}

func (f fixer) apply(ctx context.Context, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, fixes []RunFix) Applied {
	// A bug on one node fails the job, rather than crash the worker
	var wg jobs.Group
	var mu sync.Mutex
	applied := Applied{Renewed: map[uuid.UUID]ssh.PublicKey{}}
	for _, n := range c.Nodes {
		var mine []indexedFix
		for i, fix := range fixes {
			if fix.NodeID == n.ID {
				mine = append(mine, indexedFix{fix, i})
			}
		}
		if len(mine) == 0 {
			continue
		}
		// Stable, so the rest keep their order
		slices.SortStableFunc(mine, func(a, b indexedFix) int { return boolCmp(a.Fix.Restart, b.Fix.Restart) })
		wg.Go(func() {
			key, ran, done := f.fixNode(ctx, n, known[n.ID], mine)
			mu.Lock()
			defer mu.Unlock()
			if key != nil {
				applied.Renewed[n.ID] = key
			}
			applied.Ran, applied.Done = append(applied.Ran, ran...), append(applied.Done, done...)
		})
	}
	gone := 0
	for _, fix := range fixes {
		if !slices.ContainsFunc(c.Nodes, func(n nodes.Node) bool { return n.ID == fix.NodeID }) {
			gone++
		}
	}
	if gone > 0 {
		f.log(uuid.Nil, LevelWarning, fmt.Sprintf("Left out %s for nodes removed from the cluster.", prose.Plural(gone, "fix", "fixes")))
	}
	// What the other nodes' fixes did is kept, so it's recorded: a host key put back that isn't would lock Velrod out
	if err := wg.Wait(); err != nil {
		var b *jobs.BugError
		errors.As(err, &b)
		f.log(uuid.Nil, LevelError, fmt.Sprintf("A bug stopped the fixes on a node (%v), so what they ran there isn't recorded. The checks that follow show where it is.", b.Value))
	}
	slices.Sort(applied.Ran)
	slices.Sort(applied.Done)
	return applied
}

func boolCmp(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return 1
	}
	return -1
}

// fixNode runs a node's fixes. It returns the node's new host key if one of them made it new ones, and the places of
// the fixes that ran, in whole or in part, and of those that all ran.
func (f fixer) fixNode(ctx context.Context, n nodes.Node, known ssh.PublicKey, fixes []indexedFix) (renewed ssh.PublicKey, ran, done []int) {
	ctx, cancel := context.WithTimeout(ctx, fixTimeout)
	defer cancel()
	log := func(level Level, message string) { f.log(n.ID, level, message) }
	notRun, verb := "The fixes didn't run: ", "run"
	if f.undo {
		notRun, verb = "The fixes weren't undone: ", "undo"
	}
	if known == nil {
		log(LevelError, notRun+"Velrod has no host key recorded for this server, so it can't be sure it's the one that was checked.")
		return nil, nil, nil
	}
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
	log(LevelInfo, fmt.Sprintf("Connecting to %s on port %d as %s, to %s %s.", target.Address, target.Port, target.User, verb, prose.Plural(len(fixes), "fix", "fixes")))
	client, err := f.dial(ctx, target, f.signer, known)
	if err != nil {
		log(LevelError, notRun+loginFailed(target, err).Message)
		return nil, nil, nil
	}
	// Nil when a restart didn't bring the node back
	defer func() {
		if client != nil {
			client.Close()
		}
	}()
	root, sudo := CheckSudo(ctx, client, target.User)
	if sudo.Status == Failed {
		log(LevelError, notRun+sudo.Message)
		return nil, nil, nil
	}
	asRoot := func(cmd string) string {
		// Output and errors in one stream, in the order they came
		cmd = "bash -c " + remote.Quote("exec 2>&1\n"+cmd)
		if root {
			return cmd
		}
		return "sudo -n " + cmd
	}

	var restart, clock bool
	var waiting []int
	for _, fix := range fixes {
		if f.undo {
			log(LevelInfo, fmt.Sprintf("Undoing the fix for %s.", fix.Title))
		} else {
			log(LevelInfo, fmt.Sprintf("Fixing %s. %s", fix.Title, fix.Fix.Summary))
		}
		ran = append(ran, fix.at)
		ok := f.runFix(ctx, client, asRoot, fix.RunFix, log)
		// Even if a command after it failed, keys it made are the ones the SSH server uses from its next start
		if fix.Check == HostKeysCheck {
			if key := f.newHostKey(ctx, target, client, known, log); key != nil {
				known, renewed = key, key
			}
		}
		if !ok {
			continue
		}
		if f.undo {
			log(LevelSuccess, fmt.Sprintf("Undid the fix for %s.", fix.Title))
		} else {
			log(LevelSuccess, fmt.Sprintf("Ran the fix for %s.", fix.Title))
		}
		restart = restart || fix.Fix.Restart
		clock = clock || fix.Check == "clock"
		// Done once a restart, if it asks for one, brings the node back
		if fix.Fix.Restart {
			waiting = append(waiting, fix.at)
		} else {
			done = append(done, fix.at)
		}
	}
	if restart {
		if client = f.restart(ctx, target, known, client, asRoot, log); client == nil {
			return renewed, ran, done
		}
		done = append(done, waiting...)
	}
	// Undoing turns time sync off, if anything, so there's no clock to wait for
	if (restart || clock) && !f.undo {
		f.waitForClock(ctx, client, log)
	}
	return renewed, ran, done
}

// newHostKey reads the node's SSH host keys over the login Velrod trusts, and returns the one of the type it recorded,
// or nil if that hasn't changed. It then logs in with it, to confirm the SSH server uses it.
func (f fixer) newHostKey(ctx context.Context, target remote.Target, client session, old ssh.PublicKey, log func(Level, string)) ssh.PublicKey {
	var keys []ssh.PublicKey
	if out, err := client.Run(ctx, "cat /etc/ssh/ssh_host_*_key.pub", nil); err == nil {
		// Each call parses the next key it knows, skipping the lines it doesn't
		for rest := out.Stdout; len(rest) > 0; {
			key, _, _, next, err := ssh.ParseAuthorizedKey(rest)
			if err != nil {
				break
			}
			keys, rest = append(keys, key), next
		}
	}
	i := slices.IndexFunc(keys, func(k ssh.PublicKey) bool { return k.Type() == old.Type() })
	if i < 0 {
		i = slices.IndexFunc(keys, func(k ssh.PublicKey) bool { return k.Type() == ssh.KeyAlgoED25519 })
	}
	if i < 0 && len(keys) > 0 {
		i = 0
	}
	if i < 0 {
		log(LevelError, "Velrod couldn't read the server's SSH host keys in /etc/ssh, so it can't record its new one, and it won't log in "+
			"to a server whose key changed. Make sure the server has keys there, then remove the node and add it again.")
		return nil
	}
	key := keys[i]
	if bytes.Equal(key.Marshal(), old.Marshal()) {
		return nil
	}

	known := fmt.Sprintf("The server's new host key is %s, which Velrod recognizes it by from now on", ssh.FingerprintSHA256(key))
	if f.undo {
		known = fmt.Sprintf("The server's host key is %s again, which Velrod recognizes it by from now on", ssh.FingerprintSHA256(key))
	}
	var err error
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(f.every):
			}
		}
		var next session
		if next, err = f.dial(ctx, target, f.signer, key); err == nil {
			next.Close()
			log(LevelSuccess, known+". Logged in with it.")
			return key
		}
	}
	if _, ok := errors.AsType[*remote.HostKeyError](err); ok {
		log(LevelWarning, known+", but its SSH server still uses the old ones. Restart it with systemctl restart ssh.service, then check again.")
	} else {
		log(LevelWarning, fmt.Sprintf("%s, but Velrod couldn't log in again to confirm the SSH server uses it: %v.", known, err))
	}
	return key
}

// runFix runs the fix's commands in order, logging each and its output, and reports whether they all succeeded.
func (f fixer) runFix(ctx context.Context, client session, asRoot func(string) string, fix RunFix, log func(Level, string)) bool {
	for _, cmd := range fix.Fix.Commands {
		log(LevelInfo, "# "+cmd)
		cmdCtx, cancel := context.WithTimeout(ctx, commandTimeout)
		out, err := client.Run(cmdCtx, asRoot(cmd), nil)
		cancel()
		logOutput(log, out.Stdout)
		switch {
		case err != nil:
			log(LevelError, fmt.Sprintf("%s stopped: the command couldn't run: %v.", f.what(fix), err))
			return false
		case out.ExitCode != 0:
			log(LevelError, fmt.Sprintf("%s stopped: the command exited with status %d.", f.what(fix), out.ExitCode))
			return false
		}
	}
	return true
}

// what names what runs, a fix or the undoing of one, at the start of a sentence.
func (f fixer) what(fix RunFix) string {
	if f.undo {
		return "Undoing the fix for " + fix.Title
	}
	return "The fix for " + fix.Title
}

// logOutput logs what a command printed, a line at a time and indented under it, keeping the last maxOutputLines.
func logOutput(log func(Level, string), out []byte) {
	text := strings.TrimRight(terminalText(string(out)), "\n ")
	if text == "" {
		return
	}
	lines := strings.Split(text, "\n")
	if left := len(lines) - maxOutputLines; left > 0 {
		log(LevelInfo, fmt.Sprintf("  (%s of output left out)", prose.Plural(left, "line", "lines")))
		lines = lines[left:]
	}
	for _, line := range lines {
		log(LevelInfo, "  "+strings.TrimRight(line, " \t"))
	}
}

// terminalText is what a terminal would show of out: progress that redraws a line with carriage returns, as apt's and
// dpkg's does, leaves only its last state.
func terminalText(out string) string {
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		if j := strings.LastIndex(line, "\r"); j >= 0 {
			line = line[j+1:]
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// restart restarts the node and waits for it to come back with a new boot ID, which tells a restarted server from
// one still shutting down. It returns a login to the restarted node, or nil if it didn't come back.
func (f fixer) restart(ctx context.Context, target remote.Target, known ssh.PublicKey, client session, asRoot func(string) string,
	log func(Level, string)) session {
	before := bootID(ctx, client)
	log(LevelInfo, "Restarting the server.")
	// The connection drops as the server goes down, so how the command ends says nothing
	_, _ = client.Run(ctx, asRoot("systemctl reboot"), nil)
	client.Close()

	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, restartTimeout)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			log(LevelError, fmt.Sprintf("The server didn't come back within %s.", formatDuration(restartTimeout)))
			return nil
		case <-time.After(f.every):
		}
		next, err := f.dial(ctx, target, f.signer, known)
		if hostKeyErr, ok := errors.AsType[*remote.HostKeyError](err); ok {
			log(LevelError, "The server came back with a different host key, so Velrod stopped: "+hostKeyErr.Error()+".")
			return nil
		}
		if err != nil {
			continue
		}
		if id := bootID(ctx, next); id != "" && id != before {
			log(LevelSuccess, fmt.Sprintf("The server is back, after %s.", formatDuration(time.Since(started))))
			return next
		}
		next.Close()
	}
}

// bootID is the kernel's ID for the current boot, which changes with every restart; empty if it can't be read.
func bootID(ctx context.Context, client runner) string {
	out, err := client.Run(ctx, "cat /proc/sys/kernel/random/boot_id", nil)
	if err != nil || out.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(string(out.Stdout))
}

// waitForClock waits for the node's clock to synchronize with a time server, so the clock check sees it settled.
func (f fixer) waitForClock(ctx context.Context, client runner, log func(Level, string)) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	log(LevelInfo, "Waiting for the clock to synchronize with a time server.")
	for {
		out, err := client.Run(ctx, "timedatectl show -p NTPSynchronized --value", nil)
		if err == nil && strings.TrimSpace(string(out.Stdout)) == "yes" {
			log(LevelSuccess, "The clock is synchronized.")
			return
		}
		select {
		case <-ctx.Done():
			log(LevelWarning, fmt.Sprintf("The clock hasn't synchronized within %s; the clock check says what to look at.", formatDuration(syncTimeout)))
			return
		case <-time.After(f.every):
		}
	}
}
