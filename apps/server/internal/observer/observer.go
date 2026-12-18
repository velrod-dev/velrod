// Package observer is Velrod's read-only account in a cluster, which reads the cluster's Nodes and their usage. Setting
// a cluster up gives the account its access, and so does connecting one.
package observer

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"strings"
)

//go:embed observer.yaml
var template string

// Name is the account's, in kube-system.
const Name = "velrod-observer"

// Apply applies Manifest, from stdin, as root on a control plane, with kubeadm's admin.conf. It applies on the server,
// as Velrod's field manager, so applying it again changes nothing.
const Apply = "kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s " +
	"apply --server-side --field-manager velrod --force-conflicts -f -"

var (
	// Revision names what the account may read, as this Velrod gives it, so Velrod can tell a cluster whose account an
	// older Velrod gave, or none did
	Revision = revision()
	// Manifest is the account, its ClusterRole and the binding between them, each marked with Revision
	Manifest = strings.ReplaceAll(template, `"REVISION"`, `"`+Revision+`"`)
	// Script is Apply with Manifest inside it, for a login that reads the script itself from stdin
	Script = Apply + " <<'VELROD'\n" + Manifest + "VELROD\n"
)

func revision() string {
	sum := sha256.Sum256([]byte(template))
	return hex.EncodeToString(sum[:6])
}
