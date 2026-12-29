package remote

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

// Login is a login to a node, as a *Client is; tests fake it.
type Login interface {
	Run(ctx context.Context, cmd string, stdin io.Reader) (Output, error)
	Stream(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) (Output, error)
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	Close() error
}

// RootLogin is a login that runs scripts as root: as itself when it's root's, otherwise through sudo, which mustn't ask
// for a password.
type RootLogin struct {
	Login
	root bool
}

// NewRootLogin reads whether l, logged in as user, is root's, so its scripts run as root the right way.
func NewRootLogin(ctx context.Context, l Login, user string) (*RootLogin, error) {
	out, err := l.Run(ctx, "id -u", nil)
	if err != nil || out.ExitCode != 0 {
		return nil, fmt.Errorf("couldn't tell whether %s is root: %w", user, Err(err, out))
	}
	return &RootLogin{Login: l, root: strings.TrimSpace(string(out.Stdout)) == "0"}, nil
}

// AsRoot runs script under bash as root, through sudo unless the login is root's, with stdin as its input.
func (r *RootLogin) AsRoot(ctx context.Context, script string, stdin io.Reader) (Output, error) {
	return r.Run(ctx, r.asRoot(script), stdin)
}

// StreamAsRoot is AsRoot with what the script prints written to stdout as it comes, however much that is.
func (r *RootLogin) StreamAsRoot(ctx context.Context, script string, stdin io.Reader, stdout io.Writer) (Output, error) {
	return r.Stream(ctx, r.asRoot(script), stdin, stdout)
}

func (r *RootLogin) asRoot(script string) string {
	cmd := "bash -c " + Quote(script)
	if !r.root {
		cmd = "sudo -n " + cmd
	}
	return cmd
}

// Err is why a command didn't do what it should have: the login's error, the last thing it wrote to stderr, or else
// its exit status.
func Err(err error, out Output) error {
	if err != nil {
		return err
	}
	if line := LastLine(string(out.Stderr)); line != "" {
		return errors.New(line)
	}
	return fmt.Errorf("exit status %d", out.ExitCode)
}

// Sections splits what a script printed into its parts, by the name on the line "=== name" before each.
func Sections(out string) map[string]string {
	parts := map[string]string{}
	var name string
	var body strings.Builder
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		if n, ok := strings.CutPrefix(sc.Text(), "=== "); ok {
			if name != "" {
				parts[name] = body.String()
			}
			name = n
			body.Reset()
			continue
		}
		body.WriteString(sc.Text() + "\n")
	}
	if name != "" {
		parts[name] = body.String()
	}
	return parts
}
