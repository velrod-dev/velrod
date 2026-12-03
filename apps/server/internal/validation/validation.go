// Package validation reports invalid input field by field, so a form can show each message beside
// the field it belongs to.
package validation

import (
	"net/netip"
	"regexp"
	"strings"
)

// FieldError says which submitted field is invalid and why. Field uses the API's field names, with
// a path for nested ones, such as "nodes[1].address". Message reads as a continuation of the
// field's label, such as "must be between 1 and 65535".
type FieldError struct {
	Field   string
	Message string
}

// Error lists every invalid field of a submission.
type Error struct {
	Fields []FieldError
}

func (e *Error) Error() string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = f.Field + " " + f.Message
	}
	return "invalid input: " + strings.Join(parts, "; ")
}

// Errors collects field errors while a submission is checked.
type Errors []FieldError

// Add records that field is invalid.
func (e *Errors) Add(field, message string) {
	*e = append(*e, FieldError{Field: field, Message: message})
}

// AddAll records the fields of a nested submission's error under prefix, such as "nodes[1].".
func (e *Errors) AddAll(prefix string, err *Error) {
	for _, f := range err.Fields {
		e.Add(prefix+f.Field, f.Message)
	}
}

// Err returns an *Error listing the collected fields, or nil when there are none.
func (e Errors) Err() error {
	if len(e) == 0 {
		return nil
	}
	return &Error{Fields: e}
}

// A DNS label (RFC 1123): what node and cluster names, and each part of a host name, must be
var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// IsDNSLabel reports whether s is a lowercase RFC 1123 label, such as control-plane-1.
func IsDNSLabel(s string) bool {
	return labelRe.MatchString(s)
}

// IsDNSName reports whether s is a lowercase RFC 1123 host name: labels joined by dots, at most
// 253 characters, without a trailing dot.
func IsDNSName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if !labelRe.MatchString(label) {
			return false
		}
	}
	return true
}

// CanonicalHost accepts an IP address or an RFC 1123 host name and returns its standard form:
// host names in lowercase without the root dot, IP addresses in their shortest notation. It rejects
// ports, schemes, brackets and IPv6 zones.
func CanonicalHost(s string) (string, bool) {
	if ip, err := netip.ParseAddr(s); err == nil {
		// A zone (fe80::1%eth0) only means something on one host, so it can't identify a node
		if ip.Zone() != "" {
			return "", false
		}
		return ip.Unmap().String(), true
	}

	host := strings.TrimSuffix(strings.ToLower(s), ".")
	if !IsDNSName(host) {
		return "", false
	}
	// An all-numeric last label would be a malformed IPv4 address, not a host name
	if last := host[strings.LastIndex(host, ".")+1:]; strings.Trim(last, "0123456789") == "" {
		return "", false
	}
	return host, true
}
