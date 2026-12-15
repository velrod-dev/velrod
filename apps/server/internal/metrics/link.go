package metrics

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// login is an SSH login to a node, as a *remote.Client is; tests fake it.
type login interface {
	Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error)
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	Close() error
}

type dialFunc func(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (login, error)

func dialSSH(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (login, error) {
	client, err := remote.Dial(ctx, t, signer, known)
	if err != nil {
		return nil, err
	}
	return client, nil
}

const (
	// requestTimeout bounds each request to a kubelet or an API server
	requestTimeout = 10 * time.Second
	// maxResponse caps what Velrod reads of a response: a Summary lists every Pod on the node
	maxResponse = 16 << 20
)

// The files a kubelet serves its certificate from, unless its config names others: one it signs itself, as kubeadm
// leaves it, or one the cluster's CA signs once serverTLSBootstrap is on
var kubeletCertFiles = []string{"/var/lib/kubelet/pki/kubelet.crt", "/var/lib/kubelet/pki/kubelet-server-current.pem"}

// link is Velrod's login to one node, kept open between reads, with an HTTPS client that reaches through it.
type link struct {
	login login
	root  bool
	// kubeletCerts are the certificates the node's kubelet serves, read from the node itself
	kubeletCerts [][]byte
	// clusterCA, once Velrod has read it, is the cluster's CA, which a kubelet's certificate may chain to instead
	clusterCA atomic.Pointer[x509.CertPool]
	kubelet   *http.Client
}

// openLink logs in to the node and reads the certificate its kubelet serves, to trust no other.
func openLink(ctx context.Context, dial dialFunc, t remote.Target, signer ssh.Signer, hostKey ssh.PublicKey) (*link, error) {
	login, err := dial(ctx, t, signer, hostKey)
	if err != nil {
		return nil, err
	}
	l := &link{login: login}
	out, err := login.Run(ctx, "id -u", nil)
	if err != nil || out.ExitCode != 0 {
		login.Close()
		return nil, fmt.Errorf("couldn't tell whether %s is root: %w", t.User, outputErr(err, out))
	}
	l.root = strings.TrimSpace(string(out.Stdout)) == "0"
	if err := l.readKubeletCerts(ctx); err != nil {
		login.Close()
		return nil, err
	}
	l.kubelet = &http.Client{Timeout: requestTimeout, Transport: l.transport(&tls.Config{
		// The kubelet's certificate names its host, not the address Velrod reaches it at, so VerifyConnection checks it
		InsecureSkipVerify: true,
		VerifyConnection:   l.verifyKubelet,
	})}
	return l, nil
}

// asRoot runs script under bash as root, through sudo unless the login is root's, with stdin as its input.
func (l *link) asRoot(ctx context.Context, script string, stdin io.Reader) (remote.Output, error) {
	cmd := "bash -c " + shellQuote(script)
	if !l.root {
		cmd = "sudo -n " + cmd
	}
	return l.login.Run(ctx, cmd, stdin)
}

// readKubeletCerts reads the certificates in the kubelet's certificate files, leaving out the private key that one of
// them holds too.
func (l *link) readKubeletCerts(ctx context.Context) error {
	out, err := l.asRoot(ctx, "sed -n '/-----BEGIN CERTIFICATE-----/,/-----END CERTIFICATE-----/p' "+strings.Join(kubeletCertFiles, " ")+" 2>/dev/null; true", nil)
	if err != nil || out.ExitCode != 0 {
		return fmt.Errorf("couldn't read the kubelet's certificate: %w", outputErr(err, out))
	}
	l.kubeletCerts = nil
	for rest := out.Stdout; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		l.kubeletCerts = append(l.kubeletCerts, block.Bytes)
	}
	return nil
}

// verifyKubelet trusts the certificate a kubelet serves when it's one of the node's own, or the cluster's CA signs it.
func (l *link) verifyKubelet(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("the kubelet served no certificate")
	}
	leaf := cs.PeerCertificates[0]
	for _, c := range l.kubeletCerts {
		if bytes.Equal(c, leaf.Raw) {
			return nil
		}
	}
	if ca := l.clusterCA.Load(); ca != nil {
		intermediates := x509.NewCertPool()
		for _, c := range cs.PeerCertificates[1:] {
			intermediates.AddCert(c)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca, Intermediates: intermediates}); err == nil {
			return nil
		}
	}
	return errKubeletCert
}

// errKubeletCert means the kubelet served a certificate that's neither in its files nor signed by the cluster's CA, as
// when it renewed its own since Velrod read them.
var errKubeletCert = errors.New("the kubelet served a certificate Velrod didn't find in " + strings.Join(kubeletCertFiles, " or ") + ", and the cluster's CA didn't sign")

// transport makes HTTPS connections through the login, keeping one open between reads.
func (l *link) transport(cfg *tls.Config) *http.Transport {
	return &http.Transport{
		DialContext:         l.login.DialContext,
		TLSClientConfig:     cfg,
		TLSHandshakeTimeout: requestTimeout,
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     2 * Interval,
	}
}

// close logs out of the node, closing the connections through the login first.
func (l *link) close() {
	l.kubelet.CloseIdleConnections()
	l.login.Close()
}

// alive reports whether the login still works, as it may not once a read through it fails.
func (l *link) alive(ctx context.Context) bool {
	out, err := l.login.Run(ctx, "true", nil)
	return err == nil && out.ExitCode == 0
}

// summary reads the Summary API of the kubelet at addr, as the account token authenticates.
func (l *link) summary(ctx context.Context, addr, token string) (summary, error) {
	var s summary
	err := getJSON(ctx, l.kubelet, "https://"+addr+"/stats/summary", token, &s)
	if errors.Is(err, errKubeletCert) {
		// The kubelet may have renewed its certificate: read it again for the next try
		if readErr := l.readKubeletCerts(ctx); readErr != nil {
			return s, readErr
		}
	}
	return s, err
}

// statusError is an HTTP response that wasn't a success.
type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string {
	if e.message != "" {
		return fmt.Sprintf("it answered %d %s: %s", e.code, http.StatusText(e.code), e.message)
	}
	return fmt.Sprintf("it answered %d %s", e.code, http.StatusText(e.code))
}

// unauthorized reports whether err is a 401, as when the account's token has expired.
func unauthorized(err error) bool {
	status, ok := errors.AsType[*statusError](err)
	return ok && status.code == http.StatusUnauthorized
}

// getJSON GETs url with token as a bearer token, and decodes the JSON it answers into v.
func getJSON(ctx context.Context, client *http.Client, url, token string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body := io.LimitReader(res.Body, maxResponse)
	if res.StatusCode != http.StatusOK {
		// A Kubernetes Status says why; a kubelet may answer plain text
		var status struct {
			Message string `json:"message"`
		}
		text, _ := io.ReadAll(io.LimitReader(body, 4096))
		if json.Unmarshal(text, &status) != nil || status.Message == "" {
			status.Message = strings.TrimSpace(string(text))
		}
		return &statusError{code: res.StatusCode, message: status.Message}
	}
	return json.NewDecoder(body).Decode(v)
}

func outputErr(err error, out remote.Output) error {
	if err != nil {
		return err
	}
	if line := lastLine(out.Stderr); line != "" {
		return errors.New(line)
	}
	return fmt.Errorf("exit status %d", out.ExitCode)
}

// lastLine is the last line of out that isn't blank, where kubectl says what went wrong after what it tried.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// shellQuote single-quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
