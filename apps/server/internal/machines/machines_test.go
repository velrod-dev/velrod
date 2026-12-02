package machines

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func valid() New {
	return New{Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root"}
}

func TestNormalizeCanonicalizes(t *testing.T) {
	tests := []struct {
		name        string
		in          New
		wantAddress string
	}{
		{"trims spaces", New{Name: " cp-1 ", Address: " 10.0.0.1 ", SSHPort: 22, SSHUser: " root "}, "10.0.0.1"},
		{"lowercases host names", New{Name: "cp-1", Address: "Node1.Example.COM", SSHPort: 22, SSHUser: "root"}, "node1.example.com"},
		{"drops the root dot", New{Name: "cp-1", Address: "node1.example.com.", SSHPort: 22, SSHUser: "root"}, "node1.example.com"},
		{"shortens IPv6", New{Name: "cp-1", Address: "2001:DB8:0:0:0:0:0:1", SSHPort: 22, SSHUser: "root"}, "2001:db8::1"},
		{"unmaps IPv4 in IPv6", New{Name: "cp-1", Address: "::ffff:10.0.0.1", SSHPort: 22, SSHUser: "root"}, "10.0.0.1"},
		{"accepts a single label", New{Name: "cp-1", Address: "localhost", SSHPort: 22, SSHUser: "root"}, "localhost"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.normalize()
			if err != nil {
				t.Fatal(err)
			}
			if got.Address != tt.wantAddress || got.Name != "cp-1" || got.SSHUser != "root" {
				t.Fatalf("got %+v, want address %q", got, tt.wantAddress)
			}
		})
	}
}

func TestNormalizeRejects(t *testing.T) {
	tests := []struct {
		name      string
		change    func(*New)
		wantField string
	}{
		{"empty name", func(n *New) { n.Name = "" }, "name"},
		{"uppercase name", func(n *New) { n.Name = "CP-1" }, "name"},
		{"name ending in a hyphen", func(n *New) { n.Name = "cp-" }, "name"},
		{"name over 63 characters", func(n *New) { n.Name = strings.Repeat("a", 64) }, "name"},
		{"empty address", func(n *New) { n.Address = "" }, "address"},
		{"address with a port", func(n *New) { n.Address = "10.0.0.1:22" }, "address"},
		{"address with a scheme", func(n *New) { n.Address = "ssh://10.0.0.1" }, "address"},
		{"IPv6 with a zone", func(n *New) { n.Address = "fe80::1%eth0" }, "address"},
		{"bracketed IPv6", func(n *New) { n.Address = "[2001:db8::1]" }, "address"},
		{"malformed IPv4", func(n *New) { n.Address = "10.0.0.256" }, "address"},
		{"host label too long", func(n *New) { n.Address = strings.Repeat("a", 64) + ".com" }, "address"},
		{"port zero", func(n *New) { n.SSHPort = 0 }, "sshPort"},
		{"port too high", func(n *New) { n.SSHPort = 65536 }, "sshPort"},
		{"uppercase user", func(n *New) { n.SSHUser = "Root" }, "sshUser"},
		{"user starting with a digit", func(n *New) { n.SSHUser = "1admin" }, "sshUser"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := valid()
			tt.change(&n)
			_, err := n.normalize()
			invalid, ok := errors.AsType[*ValidationError](err)
			if !ok {
				t.Fatalf("err = %v, want a *ValidationError", err)
			}
			if len(invalid.Fields) != 1 || invalid.Fields[0].Field != tt.wantField {
				t.Fatalf("fields = %+v, want only %q", invalid.Fields, tt.wantField)
			}
		})
	}
}

func TestNormalizeReportsEveryInvalidField(t *testing.T) {
	_, err := New{}.normalize()
	invalid, ok := errors.AsType[*ValidationError](err)
	if !ok {
		t.Fatalf("err = %v, want a *ValidationError", err)
	}
	var fields []string
	for _, f := range invalid.Fields {
		fields = append(fields, f.Field)
	}
	if want := []string{"name", "address", "sshPort", "sshUser"}; !slices.Equal(fields, want) {
		t.Fatalf("fields = %v, want %v", fields, want)
	}
}
