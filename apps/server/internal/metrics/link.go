package metrics

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	"sigs.k8s.io/yaml"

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

//go:embed kubelet-tls.sh
var kubeletTLSScript string

// The files a kubelet serves its certificate from, unless its flags or config name another: one it signs itself, as
// kubeadm leaves it, or one the cluster's CA signs once serverTLSBootstrap is on
var defaultKubeletCerts = []string{"/var/lib/kubelet/pki/kubelet.crt", "/var/lib/kubelet/pki/kubelet-server-current.pem"}

// link is Velrod's login to one node, kept open between reads, with the HTTPS clients that reach through it: to the
// node's kubelet, and from a control plane to the cluster's API server.
type link struct {
	login login
	root  bool
	// kubeletCerts are the certificates the node's kubelet serves, read from the node itself
	kubeletCerts [][]byte
	// clusterCA, once Velrod has read it, is the cluster's CA, which a kubelet's certificate may chain to instead
	clusterCA atomic.Pointer[x509.CertPool]
	kubelet   *http.Client
	// api reaches the API server trusting apiCA, made on the first read of it through the login
	api   *http.Client
	apiCA *x509.CertPool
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
	cmd := "bash -c " + remote.Quote(script)
	if !l.root {
		cmd = "sudo -n " + cmd
	}
	return l.login.Run(ctx, cmd, stdin)
}

// readKubeletCerts reads the certificates the kubelet may serve, from the node's files: the one its flags or config
// name, as kubeadm's name none, then those it serves from otherwise. It leaves out the private key one of them holds.
func (l *link) readKubeletCerts(ctx context.Context) error {
	out, err := l.asRoot(ctx, kubeletTLSScript, nil)
	if err != nil || out.ExitCode != 0 {
		return fmt.Errorf("couldn't read the kubelet's config: %w", outputErr(err, out))
	}
	files := append(kubeletCertFile(sections(string(out.Stdout))), defaultKubeletCerts...)
	for i, f := range files {
		files[i] = remote.Quote(f)
	}
	out, err = l.asRoot(ctx, "sed -n '/-----BEGIN CERTIFICATE-----/,/-----END CERTIFICATE-----/p' "+strings.Join(files, " ")+" 2>/dev/null; true", nil)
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

// kubeletCertFile is the certificate file the kubelet's flags or config name, as kubelet-tls.sh printed them, a
// relative path in the config being from the config's directory; none when neither names one.
func kubeletCertFile(s map[string]string) []string {
	args := strings.Split(strings.TrimSpace(s["args"]), "\n")
	cert := ""
	// The last given wins, as --name=value or --name value
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "--tls-cert-file="); ok {
			cert = v
		} else if a == "--tls-cert-file" && i+1 < len(args) {
			cert = args[i+1]
		}
	}
	if cert != "" {
		return []string{cert}
	}
	var config struct {
		TLSCertFile string `json:"tlsCertFile"`
	}
	if yaml.Unmarshal([]byte(s["config"]), &config) != nil || config.TLSCertFile == "" {
		return nil
	}
	if path.IsAbs(config.TLSCertFile) {
		return []string{config.TLSCertFile}
	}
	return []string{path.Join(path.Dir(strings.TrimSpace(s["configPath"])), config.TLSCertFile)}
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
var errKubeletCert = errors.New("the kubelet served a certificate that isn't in the files its flags, its config or kubeadm name, and the cluster's CA didn't sign")

// transport makes HTTPS connections through the login, keeping one open between reads, which HTTP/2 carries requests
// made at once over.
func (l *link) transport(cfg *tls.Config) *http.Transport {
	return &http.Transport{
		DialContext:         l.login.DialContext,
		TLSClientConfig:     cfg,
		TLSHandshakeTimeout: requestTimeout,
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     2 * Interval,
		ForceAttemptHTTP2:   true,
	}
}

// apiServer is the cluster's API server, as a reads it through the login, a control plane's.
func (l *link) apiServer(a *access) kubeAPI {
	if l.api == nil || !l.apiCA.Equal(a.ca) {
		if l.api != nil {
			l.api.CloseIdleConnections()
		}
		l.api, l.apiCA = &http.Client{Timeout: requestTimeout, Transport: l.transport(&tls.Config{RootCAs: a.ca})}, a.ca
	}
	return kubeAPI{access: a, client: l.api}
}

// close logs out of the node, closing the connections through the login first.
func (l *link) close() {
	l.kubelet.CloseIdleConnections()
	if l.api != nil {
		l.api.CloseIdleConnections()
	}
	l.login.Close()
}

// alive reports whether the login still works, as it may not once a read through it fails.
func (l *link) alive(ctx context.Context) bool {
	out, err := l.login.Run(ctx, "true", nil)
	return err == nil && out.ExitCode == 0
}

// summary reads the Summary API of the kubelet at addr, as the account a, trusting a certificate the cluster's CA signs.
func (l *link) summary(ctx context.Context, addr string, a *access) (summary, error) {
	var s summary
	l.clusterCA.Store(a.ca)
	err := getJSON(ctx, l.kubelet, "https://"+addr+"/stats/summary", a.token, &s)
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

// get GETs url with token as a bearer token, and returns the response when its status is one of want, or else a
// *statusError saying why not.
func get(ctx context.Context, client *http.Client, url, token string, want ...int) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil || slices.Contains(want, res.StatusCode) {
		return res, err
	}
	defer res.Body.Close()
	// A Kubernetes Status says why; a kubelet may answer plain text
	var status struct {
		Message string `json:"message"`
	}
	text, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if json.Unmarshal(text, &status) != nil || status.Message == "" {
		status.Message = strings.TrimSpace(string(text))
	}
	return nil, &statusError{code: res.StatusCode, message: status.Message}
}

// getJSON GETs url with token as a bearer token, and decodes the JSON it answers into v.
func getJSON(ctx context.Context, client *http.Client, url, token string, v any) error {
	res, err := get(ctx, client, url, token, http.StatusOK)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(io.LimitReader(res.Body, maxResponse)).Decode(v)
}

func outputErr(err error, out remote.Output) error {
	if err != nil {
		return err
	}
	if line := remote.LastLine(string(out.Stderr)); line != "" {
		return errors.New(line)
	}
	return fmt.Errorf("exit status %d", out.ExitCode)
}
