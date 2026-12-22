package kube

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// SignerSource gives Velrod's own SSH key, which it logs in to servers with.
type SignerSource interface {
	Signer(ctx context.Context) (ssh.Signer, error)
}

type dialFunc func(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (remote.Login, error)

func dialSSH(ctx context.Context, t remote.Target, signer ssh.Signer, known ssh.PublicKey) (remote.Login, error) {
	c, err := remote.Dial(ctx, t, signer, known)
	if err != nil {
		return nil, err
	}
	go c.KeepAlive()
	return c, nil
}

// ControlPlanes logs in to clusters' control planes as root, where kubectl with kubeadm's admin.conf may change
// anything in the cluster.
type ControlPlanes struct {
	keys     SignerSource
	hostKeys func(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error)
	dial     dialFunc
}

// NewControlPlanes returns ControlPlanes that log in with the key keys gives, trusting the host keys recorded in pool.
func NewControlPlanes(pool *pgxpool.Pool, keys SignerSource) *ControlPlanes {
	return &ControlPlanes{keys: keys, dial: dialSSH,
		hostKeys: func(ctx context.Context, clusterID uuid.UUID) (map[uuid.UUID]ssh.PublicKey, error) {
			return nodes.HostKeys(ctx, pool, clusterID)
		}}
}

// LoginError says why Velrod couldn't log in to a cluster's control plane, in a sentence for the person to act on.
type LoginError struct {
	Reason string
}

func (e *LoginError) Error() string { return e.Reason }

// LogIn logs in to the cluster's control plane as root, trusting no host key but the one Velrod recorded for it. It
// returns a *LoginError when the cluster or the server is why it couldn't, and another error when Velrod's own key or
// the host keys couldn't be read.
func (c *ControlPlanes) LogIn(ctx context.Context, cl clusters.Cluster) (*remote.RootLogin, error) {
	cp, ok := controlPlane(cl)
	if !ok {
		return nil, &LoginError{"The cluster has no control plane in Velrod to reach it through."}
	}
	hostKeys, err := c.hostKeys(ctx, cl.ID)
	if err != nil {
		return nil, fmt.Errorf("read the cluster's host keys: %w", err)
	}
	if hostKeys[cp.ID] == nil {
		return nil, &LoginError{fmt.Sprintf("Velrod has no host key recorded for %s, its control plane, so it can't be sure it's the right server.", cp.Name)}
	}
	signer, err := c.keys.Signer(ctx)
	if err != nil {
		return nil, fmt.Errorf("read Velrod's SSH key: %w", err)
	}
	t := remote.Target{Address: cp.Address, Port: cp.SSHPort, User: cp.SSHUser}
	login, err := c.dial(ctx, t, signer, hostKeys[cp.ID])
	if err != nil {
		return nil, &LoginError{fmt.Sprintf("Velrod couldn't log in to %s, the control plane: %s", cp.Name, precheck.LoginProblem(t, err))}
	}
	root, err := remote.NewRootLogin(ctx, login, t.User)
	if err != nil {
		login.Close()
		return nil, &LoginError{fmt.Sprintf("Velrod couldn't run commands as root on %s, the control plane: %s.", cp.Name, err)}
	}
	return root, nil
}

// controlPlane is the cluster's control plane, which it lists first.
func controlPlane(cl clusters.Cluster) (nodes.Node, bool) {
	for _, n := range cl.Nodes {
		if n.Role == nodes.RoleControlPlane {
			return n, true
		}
	}
	return nodes.Node{}, false
}
