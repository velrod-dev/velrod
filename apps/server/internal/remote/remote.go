// Package remote runs commands on nodes over SSH, logged in with Velrod's own key.
package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// handshakeTimeout bounds connecting, the SSH handshake and logging in
	handshakeTimeout = 15 * time.Second
	// aliveEvery is how often KeepAlive asks the node whether it's there, and how long the node has to answer
	aliveEvery = 15 * time.Second
	// maxOutput caps what a command's stdout and stderr each keep, so a runaway command can't exhaust memory
	maxOutput = 4 << 20
)

// ErrUnreachable means no TCP connection to the node's SSH port could be made.
var ErrUnreachable = errors.New("can't connect to the node")

// ErrAuth means the node's SSH server refused Velrod's key for the user.
var ErrAuth = errors.New("the node refused Velrod's key")

// HostKeyError means the node presented a different host key from the one Velrod recorded for it.
type HostKeyError struct {
	Want, Got ssh.PublicKey
}

func (e *HostKeyError) Error() string {
	return fmt.Sprintf("the node's SSH host key is %s, not %s as recorded", ssh.FingerprintSHA256(e.Got), ssh.FingerprintSHA256(e.Want))
}

// Target is where and as whom Velrod logs in to a node.
type Target struct {
	Address string
	Port    int
	User    string
}

func (t Target) String() string {
	return net.JoinHostPort(t.Address, strconv.Itoa(t.Port))
}

// Client is a logged-in SSH connection to a node.
type Client struct {
	conn *ssh.Client
	// HostKey is the host key the node presented, which a first connection records
	HostKey ssh.PublicKey
}

// Dial connects to t and logs in with signer. Given the node's recorded host key, it refuses any other
// with a *HostKeyError; given nil, it accepts the key the node presents, for the caller to record.
func Dial(ctx context.Context, t Target, signer ssh.Signer, known ssh.PublicKey) (*Client, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	var presented ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User: t.User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			presented = key
			if known != nil && !bytes.Equal(key.Marshal(), known.Marshal()) {
				return &HostKeyError{Want: known, Got: key}
			}
			return nil
		},
		HostKeyAlgorithms: hostKeyAlgorithms(known),
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", t.String())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	// The handshake doesn't watch ctx, so closing the connection is what stops it
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, t.String(), cfg)
	if !stop() {
		if err == nil {
			sshConn.Close()
		}
		return nil, fmt.Errorf("log in to %s: %w", t, ctx.Err())
	}
	if err != nil {
		conn.Close()
		if hostKeyErr, ok := errors.AsType[*HostKeyError](err); ok {
			return nil, hostKeyErr
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fmt.Errorf("%w: %w", ErrAuth, err)
		}
		return nil, fmt.Errorf("log in to %s: %w", t, err)
	}
	return &Client{conn: ssh.NewClient(sshConn, chans, reqs), HostKey: presented}, nil
}

// hostKeyAlgorithms asks for the type of key Velrod recorded, so a node with several host keys presents
// the same one each time; for a first connection, it prefers the modern types.
func hostKeyAlgorithms(known ssh.PublicKey) []string {
	if known == nil {
		return []string{
			ssh.KeyAlgoED25519,
			ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
			ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
		}
	}
	if known.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{known.Type()}
}

// Output is what a command printed and how it exited.
type Output struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// KeepAlive asks the node now and then whether it's still there, until the connection ends, and ends it once the node
// leaves one unanswered. One that broke without a word, as when the node lost power, would otherwise hold up whatever
// goes through it until TCP gives up on it, a quarter of an hour later.
func (c *Client) KeepAlive() { c.keepAlive(aliveEvery) }

func (c *Client) keepAlive(every time.Duration) {
	for {
		time.Sleep(every)
		late := time.AfterFunc(every, func() { c.conn.Close() })
		// As OpenSSH's own client asks; a server that doesn't know the request answers so
		_, _, err := c.conn.SendRequest("keepalive@openssh.com", true, nil)
		if !late.Stop() || err != nil {
			return
		}
	}
}

// Run runs cmd through the login user's shell, with stdin as its input, and waits for it to exit or for
// ctx to end. A command that exits with a non-zero status is not an error: its code is in the Output.
func (c *Client) Run(ctx context.Context, cmd string, stdin io.Reader) (Output, error) {
	return within(ctx, func() (Output, error) {
		var stdout cappedBuffer
		out, err := c.run(ctx, cmd, stdin, &stdout)
		out.Stdout = stdout.Bytes()
		return out, err
	})
}

// Stream is Run with what cmd prints written to stdout as it comes, however much that is, rather than kept in the Output.
func (c *Client) Stream(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) (Output, error) {
	return within(ctx, func() (Output, error) { return c.run(ctx, cmd, stdin, stdout) })
}

// within is what run returns, unless ctx ends first: opening and closing a session wait for the node, however long it takes
// to answer.
func within(ctx context.Context, run func() (Output, error)) (Output, error) {
	type result struct {
		out Output
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := run()
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		return r.out, r.err
	case <-ctx.Done():
		return Output{}, ctx.Err()
	}
}

func (c *Client) run(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) (Output, error) {
	session, err := c.conn.NewSession()
	if err != nil {
		return Output{}, err
	}
	defer session.Close()

	var stderr cappedBuffer
	session.Stdout, session.Stderr, session.Stdin = stdout, &stderr, stdin
	stop := context.AfterFunc(ctx, func() { session.Close() })
	err = session.Run(cmd)
	if !stop() {
		return Output{}, ctx.Err()
	}
	out := Output{Stderr: stderr.Bytes()}
	if exitErr, ok := errors.AsType[*ssh.ExitError](err); ok {
		out.ExitCode = exitErr.ExitStatus()
		return out, nil
	}
	return out, err
}

// DialContext opens a TCP connection to addr from the node, as ssh -L does: the node resolves addr and connects to it.
func (c *Client) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return c.conn.DialContext(ctx, network, addr)
}

// Quote single-quotes s for a POSIX shell.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// LastLine is the last line of out that isn't blank, where a command such as kubectl or sudo says what went wrong
// after what it tried.
func LastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// Close ends the connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// cappedBuffer keeps the first maxOutput bytes written to it and drops the rest.
type cappedBuffer struct {
	bytes.Buffer
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
