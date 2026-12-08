package nodes

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

func valid() New {
	return New{Role: RoleWorker, Name: "cp-1", Address: "10.0.0.1", SSHPort: 22, SSHUser: "root"}
}

func TestNormalizeCanonicalizes(t *testing.T) {
	tests := []struct {
		name        string
		in          New
		wantAddress string
	}{
		{"trims spaces", New{Role: RoleWorker, Name: " cp-1 ", Address: " 10.0.0.1 ", SSHPort: 22, SSHUser: " root "}, "10.0.0.1"},
		{"lowercases host names", New{Role: RoleWorker, Name: "cp-1", Address: "Node1.Example.COM", SSHPort: 22, SSHUser: "root"}, "node1.example.com"},
		{"drops the root dot", New{Role: RoleWorker, Name: "cp-1", Address: "node1.example.com.", SSHPort: 22, SSHUser: "root"}, "node1.example.com"},
		{"shortens IPv6", New{Role: RoleWorker, Name: "cp-1", Address: "2001:DB8:0:0:0:0:0:1", SSHPort: 22, SSHUser: "root"}, "2001:db8::1"},
		{"unmaps IPv4 in IPv6", New{Role: RoleWorker, Name: "cp-1", Address: "::ffff:10.0.0.1", SSHPort: 22, SSHUser: "root"}, "10.0.0.1"},
		{"accepts a single label", New{Role: RoleWorker, Name: "cp-1", Address: "localhost", SSHPort: 22, SSHUser: "root"}, "localhost"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.Normalize()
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
		{"unknown role", func(n *New) { n.Role = "master" }, "role"},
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
		{"internal IP that isn't an IP", func(n *New) { n.InternalIP = "node-1" }, "internalIp"},
		{"internal IP in IPv6", func(n *New) { n.InternalIP = "2001:db8::1" }, "internalIp"},
		{"internal IP with a prefix", func(n *New) { n.InternalIP = "10.0.0.5/24" }, "internalIp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := valid()
			tt.change(&n)
			_, err := n.Normalize()
			invalid, ok := errors.AsType[*validation.Error](err)
			if !ok {
				t.Fatalf("err = %v, want a *validation.Error", err)
			}
			if len(invalid.Fields) != 1 || invalid.Fields[0].Field != tt.wantField {
				t.Fatalf("fields = %+v, want only %q", invalid.Fields, tt.wantField)
			}
		})
	}
}

func TestNormalizeReportsEveryInvalidField(t *testing.T) {
	_, err := New{}.Normalize()
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		t.Fatalf("err = %v, want a *validation.Error", err)
	}
	var fields []string
	for _, f := range invalid.Fields {
		fields = append(fields, f.Field)
	}
	if want := []string{"role", "name", "address", "sshPort", "sshUser"}; !slices.Equal(fields, want) {
		t.Fatalf("fields = %v, want %v", fields, want)
	}
}

func TestNormalizeInternalIP(t *testing.T) {
	n := valid()
	n.InternalIP = " ::ffff:192.168.1.10 "
	got, err := n.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.InternalIP != "192.168.1.10" || got.internalIP().String() != "192.168.1.10" {
		t.Fatalf("internal IP = %q, want 192.168.1.10", got.InternalIP)
	}
	// Left out, it stays unset, which the database stores as NULL
	if got, _ := valid().Normalize(); got.internalIP().IsValid() {
		t.Fatalf("internal IP = %v, want unset", got.internalIP())
	}
}

func TestLoginChecksAsNodesDo(t *testing.T) {
	got, err := Login(" Node1.Example.COM. ", 2222, " admin ")
	if err != nil || got != (remote.Target{Address: "node1.example.com", Port: 2222, User: "admin"}) {
		t.Errorf("Login = %+v, %v", got, err)
	}
	_, err = Login("https://10.0.0.1", 0, "Root")
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		t.Fatalf("err = %v, want a *validation.Error", err)
	}
	var fields []string
	for _, f := range invalid.Fields {
		fields = append(fields, f.Field)
	}
	if want := []string{"address", "sshPort", "sshUser"}; !slices.Equal(fields, want) {
		t.Errorf("invalid fields = %q, want %q", fields, want)
	}
}
