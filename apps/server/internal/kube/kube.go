// Package kube is how Velrod reaches into the clusters it manages: its accounts there, each a service account with the
// access a manifest gives it, and the tokens it reads the API server with as one of them.
package kube

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"strings"
)

// Apply applies a manifest, from stdin, as root on a control plane, with kubeadm's admin.conf. It applies on the
// server, as Velrod's field manager, so applying it again changes nothing.
const Apply = "kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s " +
	"apply --server-side --field-manager velrod --force-conflicts -f -"

// Account is one of Velrod's service accounts in a cluster's kube-system, with the manifest that gives it its access.
// Every object in the manifest carries the account's revision, so Velrod can tell a cluster whose copy an older
// Velrod gave, or none did.
type Account struct {
	Name string
	// Revision names what the manifest gives, as this Velrod has it
	Revision string
	Manifest string
}

//go:embed observer.yaml
var observerTemplate string

//go:embed deployer.yaml
var deployerTemplate string

var (
	// Observer is Velrod's read-only account, which reads the cluster's Nodes and their usage. Setting a cluster up
	// gives it its access, and so does connecting one.
	Observer = newAccount("velrod-observer", observerTemplate)
	// Deployer is Velrod's account for deploying projects' services, which may change things only in projects'
	// namespaces, with the policy over them. A cluster's first project gives it its access.
	Deployer = newAccount("velrod-deployer", deployerTemplate)
)

// newAccount is the account name, with the manifest template, whose objects carry "REVISION" where the revision goes.
func newAccount(name, template string) Account {
	sum := sha256.Sum256([]byte(template))
	revision := hex.EncodeToString(sum[:6])
	return Account{Name: name, Revision: revision, Manifest: strings.ReplaceAll(template, `"REVISION"`, `"`+revision+`"`)}
}

//go:embed prelude.sh
var preludeScript string

// Prelude is what every script Velrod runs as root on a control plane starts with: it defines k, kubectl with
// kubeadm's admin.conf; apply, which is Apply; and ensure_account, which Account's Ensure calls.
var Prelude = "apply() { " + Apply + "; }\n" + preludeScript

// Ensure is shell, for a script that starts with Prelude, that gives the account its access when the cluster's is
// missing or not at its revision.
func (a Account) Ensure() string {
	return "ensure_account " + a.Revision + " <<'VELROD'\n" + a.Manifest + "VELROD\n"
}

// Script is Apply with the account's manifest inside it, for a login that reads the script itself from stdin.
func (a Account) Script() string {
	return Apply + " <<'VELROD'\n" + a.Manifest + "VELROD\n"
}
