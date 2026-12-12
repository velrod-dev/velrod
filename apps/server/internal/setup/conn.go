package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// session is a login to a node; *remote.Client is one, and tests fake it.
type session interface {
	Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error)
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

// errNoHostKey means Velrod never recorded the node's host key, so it can't tell the node from another server.
var errNoHostKey = errors.New("Velrod has no host key recorded for this server, so it can't be sure it's the one that was checked. Check the nodes again first")

// node runs commands on a node as root: directly when Velrod logs in as root, otherwise with sudo, which the checks
// found works without a password. Commands that change the node are logged, with what they print.
type node struct {
	s    session
	sudo bool
	log  func(level runlog.Level, message string)
}

// targetOf is where Velrod logs in to the node.
func targetOf(n nodes.Node) remote.Target {
	return remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
}

// connect logs in to the node, refusing any host key but the one recorded for it.
func connect(ctx context.Context, dial dialFunc, t remote.Target, signer ssh.Signer, known ssh.PublicKey, log func(runlog.Level, string)) (*node, error) {
	if known == nil {
		return nil, errNoHostKey
	}
	s, err := dial(ctx, t, signer, known)
	if err != nil {
		// Said the way the checks say it, with what to do about it
		return nil, errors.New(precheck.LoginProblem(t, err))
	}
	out, err := s.Run(ctx, "id -u", nil)
	if err != nil || out.ExitCode != 0 {
		s.Close()
		return nil, fmt.Errorf("couldn't tell whether %s is root: %w", t.User, cmpErr(err, out))
	}
	return &node{s: s, sudo: strings.TrimSpace(string(out.Stdout)) != "0", log: log}, nil
}

func (n *node) close() { n.s.Close() }

// asRoot wraps cmd to run as root under bash.
func (n *node) asRoot(cmd string) string {
	cmd = "bash -c " + shellQuote(cmd)
	if n.sudo {
		return "sudo -n " + cmd
	}
	return cmd
}

// read runs a command that only looks, as root, and returns what it printed and whether it exited with status 0.
func (n *node) read(ctx context.Context, cmd string) (string, bool, error) {
	out, err := n.s.Run(ctx, n.asRoot(cmd), nil)
	if err != nil {
		return "", false, fmt.Errorf("couldn't run %q: %w", cmd, err)
	}
	return string(out.Stdout), out.ExitCode == 0, nil
}

// change runs a command that changes the node, as root, with stdin as its input. It logs the command and what it
// printed, and returns an error if it didn't exit with status 0.
func (n *node) change(ctx context.Context, cmd, stdin string) error {
	n.log(runlog.Info, "# "+cmd)
	// Output and errors in one stream, in the order they came
	out, err := n.s.Run(ctx, n.asRoot("exec 2>&1\n"+cmd), strings.NewReader(stdin))
	printed := strings.TrimRight(terminalText(string(out.Stdout)), "\n ")
	if printed != "" {
		for line := range strings.SplitSeq(printed, "\n") {
			n.log(runlog.Info, "  "+strings.TrimRight(line, " \t"))
		}
	}
	if err != nil {
		return fmt.Errorf("couldn't run %q: %w", cmd, err)
	}
	if out.ExitCode != 0 {
		last := printed
		if i := strings.LastIndex(printed, "\n"); i >= 0 {
			last = printed[i+1:]
		}
		if last = strings.TrimSpace(last); last != "" {
			return fmt.Errorf("%q exited with status %d: %s", cmd, out.ExitCode, last)
		}
		return fmt.Errorf("%q exited with status %d", cmd, out.ExitCode)
	}
	return nil
}

// writeFile makes path hold content, keeping a file it replaces as path+suffix, and logs what it writes when show is
// set, as it isn't for keys. It returns the change, or nil when the file held that already.
func (n *node) writeFile(ctx context.Context, path, content, suffix string, show bool) (*Change, error) {
	current, exists, err := n.read(ctx, "cat "+shellQuote(path))
	if err != nil {
		return nil, err
	}
	if exists && current == content {
		return nil, nil
	}
	change := &Change{Kind: ChangeFile, Path: path}
	if exists {
		change.Backup = path + suffix
		if err := n.change(ctx, "cp -p "+shellQuote(path)+" "+shellQuote(change.Backup), ""); err != nil {
			return nil, err
		}
	}
	if err := n.change(ctx, "cat > "+shellQuote(path)+" && chmod 0644 "+shellQuote(path), content); err != nil {
		// It may have been written in part, so it counts as changed, for undoing
		return change, err
	}
	if show {
		for line := range strings.SplitSeq(strings.TrimRight(content, "\n"), "\n") {
			n.log(runlog.Info, "  "+line)
		}
	}
	return change, nil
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

func cmpErr(err error, out remote.Output) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("exit status %d", out.ExitCode)
}

// shellQuote single-quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quoteAll quotes each of words, and joins them with spaces.
func quoteAll(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuote(w)
	}
	return strings.Join(quoted, " ")
}
