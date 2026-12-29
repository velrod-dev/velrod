package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// serve runs an SSH server that lets in only the authorized key, and returns its target and host key.
// Its commands: "cat" echoes stdin, "exit N" exits with N, and "hang" runs until the session closes.
func serve(t *testing.T, authorized ssh.PublicKey) (Target, ssh.PublicKey) {
	t.Helper()
	hostKey := newSigner(t)
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), authorized.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unknown key")
		},
	}
	cfg.AddHostKey(hostKey)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleConn(conn, cfg)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	return Target{Address: "127.0.0.1", Port: port, User: "ops"}, hostKey.PublicKey()
}

func handleConn(conn net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		conn.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChan := range chans {
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				var payload struct{ Command string }
				ssh.Unmarshal(req.Payload, &payload)
				req.Reply(true, nil)
				code := 0
				switch {
				case payload.Command == "cat":
					io.Copy(ch, ch)
				case strings.HasPrefix(payload.Command, "exit "):
					code, _ = strconv.Atoi(strings.TrimPrefix(payload.Command, "exit "))
				case payload.Command == "hang":
					io.Copy(io.Discard, ch)
					return
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
				return
			}
		}()
	}
}

func TestDialAndRun(t *testing.T) {
	signer := newSigner(t)
	target, hostKey := serve(t, signer.PublicKey())

	c, err := Dial(t.Context(), target, signer, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !bytes.Equal(c.HostKey.Marshal(), hostKey.Marshal()) {
		t.Errorf("HostKey = %s, want the server's %s", ssh.FingerprintSHA256(c.HostKey), ssh.FingerprintSHA256(hostKey))
	}

	out, err := c.Run(t.Context(), "cat", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Stdout) != "hello" || out.ExitCode != 0 {
		t.Errorf("Run(cat) = %q, exit %d; want %q, exit 0", out.Stdout, out.ExitCode, "hello")
	}

	out, err = c.Run(t.Context(), "exit 3", nil)
	if err != nil {
		t.Fatalf("a non-zero exit is not an error: %v", err)
	}
	if out.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", out.ExitCode)
	}
}

func TestDialWithRecordedHostKey(t *testing.T) {
	signer := newSigner(t)
	target, hostKey := serve(t, signer.PublicKey())

	c, err := Dial(t.Context(), target, signer, hostKey)
	if err != nil {
		t.Fatalf("the recorded key should be accepted: %v", err)
	}
	c.Close()

	other := newSigner(t).PublicKey()
	_, err = Dial(t.Context(), target, signer, other)
	hostKeyErr, ok := errors.AsType[*HostKeyError](err)
	if !ok {
		t.Fatalf("err = %v, want a *HostKeyError", err)
	}
	if !bytes.Equal(hostKeyErr.Got.Marshal(), hostKey.Marshal()) || !bytes.Equal(hostKeyErr.Want.Marshal(), other.Marshal()) {
		t.Error("the error should name the recorded key and the one the server presented")
	}
}

func TestDialRefusedKey(t *testing.T) {
	target, _ := serve(t, newSigner(t).PublicKey())
	_, err := Dial(t.Context(), target, newSigner(t), nil)
	if !errors.Is(err, ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}

func TestDialUnreachable(t *testing.T) {
	// A port that was just free, so nothing listens on it
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	_, err = Dial(t.Context(), Target{Address: "127.0.0.1", Port: port, User: "ops"}, newSigner(t), nil)
	if !errors.Is(err, ErrUnreachable) {
		t.Errorf("err = %v, want ErrUnreachable", err)
	}
}

// What a command prints is streamed whole, past what Run keeps of it
func TestStream(t *testing.T) {
	signer := newSigner(t)
	target, _ := serve(t, signer.PublicKey())
	c, err := Dial(t.Context(), target, signer, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const size = maxOutput + 1<<20
	counted := &counter{}
	if out, err := c.Stream(t.Context(), "cat", io.LimitReader(zeros{}, size), counted); err != nil || out.ExitCode != 0 || counted.n != size {
		t.Errorf("streamed %d of %d bytes, exit %d, %v", counted.n, int64(size), out.ExitCode, err)
	}
	if out, err := c.Stream(t.Context(), "exit 3", nil, counted); err != nil || out.ExitCode != 3 {
		t.Errorf("exit %d, %v", out.ExitCode, err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func TestRunStopsWhenContextEnds(t *testing.T) {
	signer := newSigner(t)
	target, _ := serve(t, signer.PublicKey())
	c, err := Dial(t.Context(), target, signer, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	stdin, _ := io.Pipe()
	_, err = c.Run(ctx, "hang", stdin)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("Run took %s to stop", time.Since(start))
	}
}

// freezing is a connection to target that, once frozen, stays open and carries nothing, as one to a node that lost power
func freezing(t *testing.T, target Target) (Target, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := target.String()
	frozen, end := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { ln.Close(); close(end) })
	carry := func(to, from net.Conn) {
		defer to.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := from.Read(buf)
			select {
			case <-frozen:
				<-end
				return
			default:
			}
			if err != nil {
				return
			}
			if _, err := to.Write(buf[:n]); err != nil {
				return
			}
		}
	}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		node, err := net.Dial("tcp", at)
		if err != nil {
			conn.Close()
			return
		}
		go carry(node, conn)
		go carry(conn, node)
	}()
	target.Port = ln.Addr().(*net.TCPAddr).Port
	return target, sync.OnceFunc(func() { close(frozen) })
}

// A command ends with its context though its node is gone, and KeepAlive ends a connection to one, but not to one that
// answers
func TestNodeGone(t *testing.T) {
	signer := newSigner(t)
	target, _ := serve(t, signer.PublicKey())
	target, freeze := freezing(t, target)
	c, err := Dial(t.Context(), target, signer, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const every = 100 * time.Millisecond
	time.Sleep(every)
	go c.keepAlive(every)
	time.Sleep(5 * every)
	if out, err := c.Run(t.Context(), "cat", strings.NewReader("hello")); err != nil || string(out.Stdout) != "hello" {
		t.Fatalf("while it answers: %q, %v", out.Stdout, err)
	}

	freeze()
	ctx, cancel := context.WithTimeout(t.Context(), every/2)
	defer cancel()
	if _, err := c.Run(ctx, "cat", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a command as the node goes: %v", err)
	}
	start := time.Now()
	if _, err := c.DialContext(t.Context(), "tcp", "127.0.0.1:6443"); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("a connection through it: %v, after %s", err, time.Since(start))
	}
}

func TestCappedBuffer(t *testing.T) {
	var b cappedBuffer
	chunk := bytes.Repeat([]byte("x"), maxOutput/2+1)
	for range 3 {
		if n, err := b.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v; it should report everything as written", n, err)
		}
	}
	if b.Len() != maxOutput {
		t.Errorf("kept %d bytes, want %d", b.Len(), maxOutput)
	}
}
