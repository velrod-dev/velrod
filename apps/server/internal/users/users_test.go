package users

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

const password = "correct horse battery staple"

func TestNormalizeTrimsAndHashes(t *testing.T) {
	v, err := New{Email: "  Ada@Example.com ", Name: " Ada Lovelace\t", Password: password}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	// The email keeps its case; uniqueness ignores it
	if v.email != "Ada@Example.com" || v.name != "Ada Lovelace" {
		t.Errorf("normalized to %q, %q", v.email, v.name)
	}
	if ok, err := passwords.Match(password, v.passwordHash); err != nil || !ok {
		t.Errorf("Match = %v, %v, want true", ok, err)
	}
}

func TestNormalizeReportsEveryInvalidField(t *testing.T) {
	valid := New{Email: "ada@example.com", Name: "Ada", Password: password}
	for _, c := range []struct {
		name string
		edit func(*New)
		want []string
	}{
		{"valid", func(*New) {}, nil},
		{"an address on a single-label host", func(n *New) { n.Email = "admin@homelab" }, nil},
		{"no @", func(n *New) { n.Email = "ada.example.com" }, []string{"email"}},
		{"two @", func(n *New) { n.Email = "ada@home@example.com" }, []string{"email"}},
		{"nothing before the @", func(n *New) { n.Email = "@example.com" }, []string{"email"}},
		{"nothing after the @", func(n *New) { n.Email = "ada@" }, []string{"email"}},
		{"a space inside", func(n *New) { n.Email = "ada lovelace@example.com" }, []string{"email"}},
		{"a no-break space inside", func(n *New) { n.Email = "ada lovelace@example.com" }, []string{"email"}},
		{"too long an address", func(n *New) { n.Email = strings.Repeat("a", 243) + "@example.com" }, []string{"email"}},
		{"the longest address", func(n *New) { n.Email = strings.Repeat("a", 242) + "@example.com" }, nil},
		{"a blank name", func(n *New) { n.Name = "   " }, []string{"name"}},
		{"a line break in the name", func(n *New) { n.Name = "Ada\nLovelace" }, []string{"name"}},
		{"the longest name", func(n *New) { n.Name = strings.Repeat("é", maxNameLength) }, nil},
		{"too long a name", func(n *New) { n.Name = strings.Repeat("é", maxNameLength+1) }, []string{"name"}},
		{"too short a password", func(n *New) { n.Password = "hunter2" }, []string{"password"}},
		{"too long a password", func(n *New) { n.Password = strings.Repeat("a", passwords.MaxLength+1) }, []string{"password"}},
		{"everything", func(n *New) { *n = New{Email: "ada", Password: "a"} }, []string{"email", "name", "password"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := valid
			c.edit(&n)
			_, err := n.normalize()
			var got []string
			if invalid, ok := errors.AsType[*validation.Error](err); ok {
				for _, f := range invalid.Fields {
					got = append(got, f.Field)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("invalid fields = %v, want %v", got, c.want)
			}
		})
	}
}

func TestRolesGivePermissions(t *testing.T) {
	for _, c := range []struct {
		role                   Role
		operate, administering bool
	}{{RoleAdmin, true, true}, {RoleOperator, true, false}, {RoleViewer, false, false}, {Role("unknown"), false, false}} {
		if c.role.Can(PermissionOperate) != c.operate || c.role.Can(PermissionAdminister) != c.administering {
			t.Errorf("%s: operate %v, administer %v", c.role, c.role.Can(PermissionOperate), c.role.Can(PermissionAdminister))
		}
	}
}

func TestNormalizeRefusesACommonPassword(t *testing.T) {
	_, err := New{Email: "ada@example.com", Name: "Ada", Password: "Password Password"}.normalize()
	if invalid, ok := errors.AsType[*validation.Error](err); !ok || len(invalid.Fields) != 1 || invalid.Fields[0].Field != "password" ||
		!strings.HasPrefix(invalid.Fields[0].Message, "is one of the most common") {
		t.Fatalf("normalize = %v, want the password marked as common", err)
	}
}
