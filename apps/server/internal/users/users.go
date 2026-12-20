// Package users keeps the people who sign in to Velrod, each with one role over everything it manages.
package users

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Role is what a person can do in Velrod, everywhere in it.
type Role string

const (
	// RoleAdmin does everything, including inviting people and changing their roles
	RoleAdmin Role = "admin"
	// RoleOperator creates, changes and removes clusters, nodes and projects
	RoleOperator Role = "operator"
	// RoleViewer sees clusters, nodes and projects, with their logs
	RoleViewer Role = "viewer"
)

// Permission is something a role lets a person do, as the contract's operation scopes name it. Everyone signed in
// sees everything.
type Permission string

const (
	// PermissionOperate creates, changes and removes clusters and nodes, and runs their checks, fixes, setups, upgrades
	// and rollbacks
	PermissionOperate Permission = "operate"
	// PermissionDeploy creates, changes and deletes projects and what runs in them
	PermissionDeploy Permission = "deploy"
	// PermissionAdminister invites people and changes their roles
	PermissionAdminister Permission = "administer"
)

// Permissions is what the role lets a person do, beyond seeing everything.
func (r Role) Permissions() []Permission {
	switch r {
	case RoleAdmin:
		return []Permission{PermissionOperate, PermissionDeploy, PermissionAdminister}
	case RoleOperator:
		return []Permission{PermissionOperate, PermissionDeploy}
	}
	return []Permission{}
}

// valid reports whether r is one of the three roles.
func (r Role) valid() bool {
	return r == RoleAdmin || r == RoleOperator || r == RoleViewer
}

const roleProblem = "must be admin, operator or viewer"

// Can reports whether the role gives p.
func (r Role) Can(p Permission) bool {
	return slices.Contains(r.Permissions(), p)
}

// User is a person with an account.
type User struct {
	ID        uuid.UUID
	Email     string
	Name      string
	Role      Role
	CreatedAt time.Time
}

// New is an account as submitted, before it's checked and stored.
type New struct {
	Email    string
	Name     string
	Password string
}

// valid is a checked account, with its password hashed.
type valid struct {
	email, name, passwordHash string
}

const (
	// The longest address mail can be sent to (RFC 5321 section 4.5.3.1.3)
	maxEmailLength = 254
	maxNameLength  = 100
)

// normalize trims and checks every field, reporting all problems in one *validation.Error, and hashes the password.
func (n New) normalize() (valid, error) {
	v := valid{email: strings.TrimSpace(n.Email), name: strings.TrimSpace(n.Name)}
	var errs validation.Errors
	if !validEmail(v.email) {
		errs.Add("email", emailProblem)
	}
	if length := utf8.RuneCountInString(v.name); length == 0 || length > maxNameLength || strings.ContainsFunc(v.name, unicode.IsControl) {
		errs.Add("name", fmt.Sprintf("must be 1 to %d characters, with no line breaks", maxNameLength))
	}
	var err error
	if v.passwordHash, err = hashPassword(n.Password, &errs); err != nil {
		return valid{}, err
	}
	return v, errs.Err()
}

// newPasswordHash hashes password, or returns a *validation.Error naming the password field that says why it can't be
// one.
func newPasswordHash(password string) (string, error) {
	var errs validation.Errors
	hash, err := hashPassword(password, &errs)
	if err != nil {
		return "", err
	}
	return hash, errs.Err()
}

// hashPassword hashes password, or adds to errs, naming the password field, if it can't be one.
func hashPassword(password string, errs *validation.Errors) (string, error) {
	hash, err := passwords.Hash(password)
	switch {
	case errors.Is(err, passwords.ErrTooShort):
		errs.Add("password", fmt.Sprintf("must have at least %d characters", passwords.MinLength))
	case errors.Is(err, passwords.ErrTooLong):
		errs.Add("password", fmt.Sprintf("can't have more than %d characters", passwords.MaxLength))
	default:
		return hash, err
	}
	return "", nil
}

const emailProblem = "must be an email address, like ada@example.com"

// validEmail is whether s is an address the database takes, of a length mail can be sent to.
func validEmail(s string) bool {
	return isEmail(s) && len(s) <= maxEmailLength
}

// isEmail is whether s has an address's shape: one @, with text on either side and no spaces or control characters.
// Velrod sends no mail, so it checks no more, and it refuses all the database's check does.
func isEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
