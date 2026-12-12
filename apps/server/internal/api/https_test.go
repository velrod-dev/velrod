package api

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// startServe serves the API on a port of its own until the test ends, returning its address and a client that trusts
// its certificate.
func startServe(t *testing.T) (string, *http.Client, context.CancelFunc, <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig, client := testTLS(t)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, ln, handler(Stores{}), tlsConfig) }()
	t.Cleanup(stop)
	return ln.Addr().String(), client, stop, done
}

func TestPlainHTTPIsRedirectedToHTTPS(t *testing.T) {
	addr, client, _, _ := startServe(t)
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req, _ := http.NewRequestWithContext(t.Context(), method, "http://"+addr+"/clusters/prod?tab=nodes", nil)
		resp, err := plain.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		// 308 keeps the method, so a POST is sent again as a POST
		if want := "https://" + addr + "/clusters/prod?tab=nodes"; resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != want {
			t.Errorf("%s: %d to %q, want 308 to %q", method, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}

	resp, err := client.Get("https://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
		t.Errorf("over HTTPS on the same port: %d over %s, want 200 over HTTP/2", resp.StatusCode, resp.Proto)
	}
}

func TestPlainHTTPWithoutAHostIsRefused(t *testing.T) {
	addr, _, _, _ := startServe(t)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "GET / HTTP/1.0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "HTTP/1.0 400") {
		t.Fatalf("status line %q (err %v), want 400", status, err)
	}
}

// A connection that sends nothing waits on its own, while others are served, and doesn't hold up shutting down.
func TestASilentConnectionHoldsUpNothing(t *testing.T) {
	addr, client, stop, done := startServe(t)
	silent, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()

	start := time.Now()
	resp, err := client.Get("https://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("a request beside a silent connection took %v", waited)
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v, want nil", err)
		}
	case <-time.After(sortTimeout / 2):
		t.Fatal("serve didn't stop while a connection sent nothing")
	}
}

// A browser that hasn't accepted the certificate fails each handshake, which is no error of Velrod's, nor is a client
// leaving before its first request.
func TestRefusedCertificatesAreLoggedAtDebug(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	addr, _, stop, done := startServe(t)
	// The default client trusts only the system's CAs, as a browser does before anyone goes on past its warning
	if _, err := http.Get("https://" + addr + "/healthz"); err == nil {
		t.Fatal("a client that doesn't trust the certificate connected")
	}
	stop()
	<-done
	if !strings.Contains(logs.String(), `level=DEBUG msg="http: TLS handshake error`) {
		t.Errorf("logged %q, want the handshake error at debug", logs.String())
	}

	logs.Reset()
	// curl hangs up this way once it refuses the certificate
	serverLog.Printf("http2: server: error reading preface from client 127.0.0.1:1234: read: connection reset by peer")
	if !strings.Contains(logs.String(), `level=DEBUG msg="http2: server: error reading preface`) {
		t.Errorf("logged %q, want a client that left before its preface at debug", logs.String())
	}

	logs.Reset()
	serverLog.Printf("http: panic serving 127.0.0.1:1234: boom")
	if !strings.Contains(logs.String(), `level=ERROR msg="http: panic serving 127.0.0.1:1234: boom"`) {
		t.Errorf("logged %q, want other server errors at error", logs.String())
	}
}
