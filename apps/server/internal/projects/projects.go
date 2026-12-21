// Package projects keeps the projects people deploy services into. Each runs in its environments, each a namespace on
// a cluster, which Velrod makes ready for services through the cluster's control plane: the namespace with its limits,
// its network isolation and the Pod Security it enforces, and Velrod's deployer let in.
package projects

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Production is the environment every project has, for now its only one.
const Production = "production"

// Project is a project with its environment.
type Project struct {
	ID          uuid.UUID
	Name        string
	Description string
	CreatedBy   actor.Actor
	CreatedAt   time.Time
	// Deleting is whether Velrod is deleting the project's namespace, after which the project goes, and Problem why its
	// latest try failed, if it did
	Deleting bool
	Problem  string
	// VisitedAt is when the person reading the project last opened it, nil if they never have
	VisitedAt   *time.Time
	Environment Environment
}

// Environment is where a project runs: a namespace on a cluster.
type Environment struct {
	ID          uuid.UUID
	Name        string
	ClusterID   uuid.UUID
	ClusterName string
	Namespace   string
}

// New is a project as submitted, before it's checked and stored. An empty Namespace means NamespaceFor's.
type New struct {
	Name        string
	Description string
	ClusterID   uuid.UUID
	Namespace   string
}

// Change is what a project's settings become: each field given is set, and each nil left as it is.
type Change struct {
	Name        *string
	Description *string
}

const (
	maxNameLength        = 50
	maxDescriptionLength = 280
	// The longest namespace name, a DNS label
	maxNamespaceLength = 63
)

// normalize trims and checks every field, filling in the namespace, and reports all problems in one
// *validation.Error.
func (n New) normalize() (New, error) {
	var errs validation.Errors
	n.Name, n.Description = strings.TrimSpace(n.Name), strings.TrimSpace(n.Description)
	checkName(n.Name, &errs)
	checkDescription(n.Description, &errs)
	if n.Namespace = strings.TrimSpace(n.Namespace); n.Namespace == "" {
		n.Namespace = NamespaceFor(n.Name)
	}
	if problem := namespaceProblem(n.Namespace); problem != "" {
		errs.Add("namespace", problem)
	}
	return n, errs.Err()
}

// normalize trims and checks the fields given.
func (c Change) normalize() (Change, error) {
	var errs validation.Errors
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		checkName(name, &errs)
		c.Name = &name
	}
	if c.Description != nil {
		description := strings.TrimSpace(*c.Description)
		checkDescription(description, &errs)
		c.Description = &description
	}
	return c, errs.Err()
}

func checkName(name string, errs *validation.Errors) {
	if n := utf8.RuneCountInString(name); n == 0 || n > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		errs.Add("name", fmt.Sprintf("must be 1 to %d characters, with no line breaks", maxNameLength))
	}
}

func checkDescription(description string, errs *validation.Errors) {
	if utf8.RuneCountInString(description) > maxDescriptionLength || strings.ContainsFunc(description, unicode.IsControl) {
		errs.Add("description", fmt.Sprintf("must be at most %d characters, with no line breaks", maxDescriptionLength))
	}
}

// namespaceProblem says why name can't be a project's namespace, or nothing when it can: it must be a DNS label, and
// not one Kubernetes or Velrod keeps for itself.
func namespaceProblem(name string) string {
	switch {
	case !validation.IsDNSLabel(name):
		return "must be 1 to 63 lowercase letters, digits and hyphens, starting and ending with a letter or digit"
	case name == "default" || strings.HasPrefix(name, "kube-"):
		return "is one Kubernetes keeps for itself"
	case name == "velrod-system":
		return "is one Velrod keeps for itself"
	}
	return ""
}

// NamespaceFor is the namespace a project named name runs its production environment in, unless it's given another:
// the name as a DNS label, with -production after it, such as acme-store-production for Acme Store.
func NamespaceFor(name string) string {
	suffix := "-" + Production
	label := Slug(name)
	if label == "" {
		label = "project"
	}
	return strings.TrimRight(label[:min(len(label), maxNamespaceLength-len(suffix))], "-") + suffix
}

// Slug is s in lowercase ASCII letters and digits, without accents, each run of anything else a hyphen, and none at
// either end, as names in Kubernetes take it.
func Slug(s string) string {
	plain, _, _ := transform.String(transform.Chain(norm.NFKD, runes.Remove(runes.In(unicode.Mn))), s)
	var b strings.Builder
	hyphen := false
	for _, r := range strings.ToLower(plain) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			hyphen = false
		} else if !hyphen && b.Len() > 0 {
			b.WriteByte('-')
			hyphen = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}
