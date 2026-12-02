// Package machines keeps track of the machines Velrod reaches over SSH.
package machines

import (
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Machine is a machine Velrod knows how to reach.
type Machine struct {
	ID        uuid.UUID
	Name      string
	Address   string
	SSHPort   int
	SSHUser   string
	CreatedAt time.Time
}

// New is a machine as submitted, before it is checked and stored.
type New struct {
	Name    string
	Address string
	SSHPort int
	SSHUser string
}

// FieldError says which submitted field is invalid and why. Field uses the API's field names.
type FieldError struct {
	Field   string
	Message string
}

// ValidationError lists every invalid field of a submitted machine.
type ValidationError struct {
	Fields []FieldError
}

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = f.Field + " " + f.Message
	}
	return "invalid machine: " + strings.Join(parts, "; ")
}

var (
	// A DNS label (RFC 1123): machine names and each part of a host name follow it
	labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	userRe  = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// normalize trims every field and writes the address in one canonical form, so the same
// machine can't be stored twice under different spellings. It reports every invalid field.
func (n New) normalize() (New, error) {
	n.Name = strings.TrimSpace(n.Name)
	n.Address = strings.TrimSpace(n.Address)
	n.SSHUser = strings.TrimSpace(n.SSHUser)

	var fields []FieldError
	if !labelRe.MatchString(n.Name) {
		fields = append(fields, FieldError{"name", "must be 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit"})
	}
	if addr, ok := canonicalAddress(n.Address); ok {
		n.Address = addr
	} else {
		fields = append(fields, FieldError{"address", "must be a host name or an IP address, without a port or scheme"})
	}
	if n.SSHPort < 1 || n.SSHPort > 65535 {
		fields = append(fields, FieldError{"sshPort", "must be between 1 and 65535"})
	}
	if !userRe.MatchString(n.SSHUser) {
		fields = append(fields, FieldError{"sshUser", "must be a Linux user name: lowercase letters, digits, underscores or hyphens, up to 32 characters"})
	}
	if fields != nil {
		return New{}, &ValidationError{Fields: fields}
	}
	return n, nil
}

// canonicalAddress accepts an IP address or an RFC 1123 host name and returns its standard form.
func canonicalAddress(s string) (string, bool) {
	if ip, err := netip.ParseAddr(s); err == nil {
		// A zone (fe80::1%eth0) only means something on one host, so it can't identify a machine
		if ip.Zone() != "" {
			return "", false
		}
		return ip.Unmap().String(), true
	}

	host := strings.TrimSuffix(strings.ToLower(s), ".")
	if host == "" || len(host) > 253 {
		return "", false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !labelRe.MatchString(label) {
			return "", false
		}
	}
	// An all-numeric last label would be a malformed IPv4 address, not a host name
	if last := host[strings.LastIndex(host, ".")+1:]; strings.Trim(last, "0123456789") == "" {
		return "", false
	}
	return host, true
}
