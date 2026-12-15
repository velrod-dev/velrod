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

// Apply applies Manifest, from stdin, after kubectl and its flags. It applies on the server, as Velrod's field manager,
// so applying it again changes nothing.
const Apply = "apply --server-side --field-manager velrod --force-conflicts -f -"

var (
	// Revision names what the account may read, as this Velrod gives it, so Velrod can tell a cluster whose account an
	// older Velrod gave, or none did
	Revision = revision()
	// Manifest is the account, its ClusterRole and the binding between them, each marked with Revision
	Manifest = strings.ReplaceAll(template, `"REVISION"`, `"`+Revision+`"`)
)

func revision() string {
	sum := sha256.Sum256([]byte(template))
	return hex.EncodeToString(sum[:6])
}
