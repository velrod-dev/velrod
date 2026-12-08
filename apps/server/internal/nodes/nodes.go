// Package nodes keeps track of the nodes Velrod reaches over SSH. Every node belongs to one
// cluster, as a control plane or a worker.
package nodes

import (
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Role is a node's part in its cluster.
type Role string

const (
	// RoleControlPlane runs the Kubernetes control plane; kubeadm calls it this (formerly "master").
	RoleControlPlane Role = "control-plane"
	// RoleWorker runs the cluster's workloads.
	RoleWorker Role = "worker"
)

// Node is a node of a cluster that Velrod knows how to reach.
type Node struct {
	ID          uuid.UUID
	ClusterID   uuid.UUID
	ClusterName string
	Role        Role
	// Status is where the node is, from the latest checks, setup and rollbacks that cover it
	Status Status
	// Removing is whether a rollback that removes the node once it's done waits or runs
	Removing bool
	// Connected is whether the node came with a cluster Velrod connected, set up by someone else
	Connected bool
	Name      string
	Address   string
	SSHPort   int
	SSHUser   string
	// InternalIP is the node's IP inside the cluster; when zero, kubeadm uses its default route's
	InternalIP netip.Addr
	CreatedAt  time.Time
}

// New is a node as submitted, before it is checked and stored.
type New struct {
	ClusterID uuid.UUID
	Role      Role
	Name      string
	Address   string
	SSHPort   int
	SSHUser   string
	// InternalIP is optional; empty means the node's default-route IP
	InternalIP string
	// Connected is whether someone else set the node up, in a cluster Velrod connected
	Connected bool
	// HostKey is the SSH host key the node presented when Velrod logged in to it, nil until it has
	HostKey ssh.PublicKey
}

var userRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Normalize trims every field and writes the addresses in one canonical form, so the same node
// can't be stored twice under different spellings. It reports every invalid field in a
// *validation.Error. The cluster it names is checked when the node is stored.
func (n New) Normalize() (New, error) {
	n.Name = strings.TrimSpace(n.Name)
	n.Address = strings.TrimSpace(n.Address)
	n.SSHUser = strings.TrimSpace(n.SSHUser)
	n.InternalIP = strings.TrimSpace(n.InternalIP)

	var errs validation.Errors
	if n.Role != RoleControlPlane && n.Role != RoleWorker {
		errs.Add("role", "must be control-plane or worker")
	}
	if !validation.IsDNSLabel(n.Name) {
		errs.Add("name", "must be 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit")
	}
	n.Address = checkLogin(&errs, n.Address, n.SSHPort, n.SSHUser)
	if n.InternalIP != "" {
		// Cluster networks are IPv4 for now, so the node's cluster IP must be too
		if ip, err := netip.ParseAddr(n.InternalIP); err == nil && ip.Unmap().Is4() {
			n.InternalIP = ip.Unmap().String()
		} else {
			errs.Add("internalIp", "must be an IPv4 address")
		}
	}
	if err := errs.Err(); err != nil {
		return New{}, err
	}
	return n, nil
}

// Login checks where and as whom Velrod logs in to a server, as it checks a node's address, SSH port and user, and
// returns the login with the address in canonical form, or a *validation.Error naming each invalid field.
func Login(address string, port int, user string) (remote.Target, error) {
	address, user = strings.TrimSpace(address), strings.TrimSpace(user)
	var errs validation.Errors
	address = checkLogin(&errs, address, port, user)
	if err := errs.Err(); err != nil {
		return remote.Target{}, err
	}
	return remote.Target{Address: address, Port: port, User: user}, nil
}

// checkLogin adds a problem for each of the login's fields that's invalid, and returns the address in canonical form.
func checkLogin(errs *validation.Errors, address string, port int, user string) string {
	canonical, ok := validation.CanonicalHost(address)
	if !ok {
		errs.Add("address", "must be a host name or an IP address, without a port or scheme")
	}
	if port < 1 || port > 65535 {
		errs.Add("sshPort", "must be between 1 and 65535")
	}
	if !userRe.MatchString(user) {
		errs.Add("sshUser", "must be a Linux user name: lowercase letters, digits, underscores or hyphens, up to 32 characters")
	}
	return canonical
}

// internalIP returns the parsed internal IP of a normalized node, or the zero Addr, which pgx
// stores as NULL.
func (n New) internalIP() netip.Addr {
	if n.InternalIP == "" {
		return netip.Addr{}
	}
	return netip.MustParseAddr(n.InternalIP)
}
