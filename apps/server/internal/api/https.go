package api

import (
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// A TLS connection opens with a handshake record (RFC 8446 section 5.1)
const tlsHandshakeRecord = 22

// sortTimeout is how long a new connection has to send its first byte, as a request has to send its headers
const sortTimeout = 10 * time.Second

// splitListener accepts connections on one port and sorts them by their first byte: TLS to one listener, and anything
// else, which is plain HTTP, to the other. Each connection is sorted on its own, so one that sends nothing holds up no
// other.
type splitListener struct {
	base       net.Listener
	tls, plain chan accepted
	closed     chan struct{}
	closeOnce  sync.Once
	closeErr   error
}

type accepted struct {
	conn net.Conn
	err  error
}

// splitTLS sorts the connections ln accepts, returning a listener for the TLS ones and one for plain HTTP. Closing
// either closes both, and ln.
func splitTLS(ln net.Listener) (tlsLn, plainLn net.Listener) {
	s := &splitListener{base: ln, tls: make(chan accepted), plain: make(chan accepted), closed: make(chan struct{})}
	go s.acceptAll()
	return sorted{s, s.tls}, sorted{s, s.plain}
}

func (s *splitListener) acceptAll() {
	for {
		c, err := s.base.Accept()
		if err != nil {
			// The TLS server retries the errors that pass, and stops accepting on any other, which then waits here until closed
			s.hand(s.tls, accepted{err: err}, nil)
			select {
			case <-s.closed:
				return
			default:
				continue
			}
		}
		go s.sort(c)
	}
}

func (s *splitListener) sort(c net.Conn) {
	first := make([]byte, 1)
	_ = c.SetReadDeadline(time.Now().Add(sortTimeout))
	if _, err := c.Read(first); err != nil {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	to := s.plain
	if first[0] == tlsHandshakeRecord {
		to = s.tls
	}
	s.hand(to, accepted{conn: &sortedConn{Conn: c, first: first}}, c)
}

// hand gives a to its listener's Accept, or closes c once the listeners are closed.
func (s *splitListener) hand(to chan accepted, a accepted, c net.Conn) {
	select {
	case to <- a:
	case <-s.closed:
		if c != nil {
			_ = c.Close()
		}
	}
}

func (s *splitListener) close() error {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.closeErr = s.base.Close()
	})
	return s.closeErr
}

// sorted is the listener for one kind of connection.
type sorted struct {
	*splitListener
	conns chan accepted
}

func (l sorted) Accept() (net.Conn, error) {
	select {
	case a := <-l.conns:
		return a.conn, a.err
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l sorted) Close() error   { return l.close() }
func (l sorted) Addr() net.Addr { return l.base.Addr() }

// sortedConn is a connection whose first byte was read to sort it, and is read again first.
type sortedConn struct {
	net.Conn
	first []byte
}

func (c *sortedConn) Read(p []byte) (int, error) {
	if len(c.first) > 0 && len(p) > 0 {
		n := copy(p, c.first)
		c.first = c.first[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// redirectToHTTPS answers a plain HTTP request with its address over HTTPS, at the same host and port, as Velrod
// serves nothing else over plain HTTP.
func redirectToHTTPS(w http.ResponseWriter, r *http.Request) {
	// HTTP/1.0 may leave the host out, and then there's nowhere to send it
	if r.Host == "" {
		http.Error(w, "Velrod answers over HTTPS only.", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusPermanentRedirect)
}

// serverLog is where net/http logs, through slog. A client that leaves before its first request goes to debug, as
// there's nothing to act on: a browser fails the TLS handshake each time it warns about Velrod's own certificate, curl
// hangs up after it, and port scanners do either. Anything else is an error.
var serverLog = log.New(serverLogWriter{}, "", 0)

// What net/http logs for a client that leaves before its first request
var clientLeftEarly = []string{"http: TLS handshake error", "http2: server: error reading preface from client"}

type serverLogWriter struct{}

func (serverLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	level := slog.LevelError
	if slices.ContainsFunc(clientLeftEarly, func(prefix string) bool { return strings.HasPrefix(msg, prefix) }) {
		level = slog.LevelDebug
	}
	slog.Log(context.Background(), level, msg)
	return len(p), nil
}
