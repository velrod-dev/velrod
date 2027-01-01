package kube

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// Exec runs a command in the Pod's container, as kubectl exec does, over SPDY: client-go's WebSockets can't go through a
// dialer, as what reaches the API server must go through the login. A command that fails is a
// k8s.io/client-go/util/exec.CodeExitError.
func (c *Conn) Exec(ctx context.Context, namespace, pod, container string, command []string, in io.Reader, out, errs io.Writer) error {
	at := c.Clients.CoreV1().RESTClient().Post().Namespace(namespace).Resource("pods").Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Container: container, Command: command, Stdin: in != nil, Stdout: out != nil, Stderr: errs != nil},
			scheme.ParameterCodec).URL()
	tlsConfig, err := rest.TLSConfigFor(c.config)
	if err != nil {
		return err
	}
	upgrader, err := spdy.NewRoundTripperWithConfig(spdy.RoundTripperConfig{
		PingPeriod:       5 * time.Second,
		UpgradeTransport: &http.Transport{DialContext: c.dial, TLSClientConfig: tlsConfig},
	})
	if err != nil {
		return err
	}
	exec, err := remotecommand.NewSPDYExecutorForTransports(bearer{next: upgrader, conn: c}, upgrader, http.MethodPost, at)
	if err != nil {
		return err
	}
	if err := exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: in, Stdout: out, Stderr: errs}); err != nil {
		return fmt.Errorf("run %s in %s: %w", command[0], pod, err)
	}
	return nil
}
