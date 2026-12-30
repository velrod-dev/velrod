package templates

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every template holds together: what it names is there, and what must differ does
func TestCatalog(t *testing.T) {
	var ids []string
	for _, tpl := range List("") {
		ids = append(ids, tpl.ID)
		if tpl.Name == "" || tpl.Summary == "" || tpl.Category == "" || len(tpl.Versions) == 0 || len(tpl.Services) == 0 {
			t.Errorf("%s lacks something: %+v", tpl.ID, tpl)
		}
		for _, s := range tpl.Services {
			vars := s.NewVariables()
			if s.Key == "" || s.Name == "" || s.CPU == 0 || s.Memory == 0 {
				t.Errorf("%s's service lacks something: %+v", tpl.ID, s)
			}
			if d := s.Database; d != nil {
				for _, key := range append([]string{d.URL, d.User, d.Password}, d.Fixed...) {
					if vars[key] == "" {
						t.Errorf("%s has no variable %s", tpl.ID, key)
					}
				}
				// Which the dashboard goes by, to say that its password can't change
				if len(d.Fixed) > 0 && !slices.Contains(d.Fixed, d.Password) {
					t.Errorf("%s fixes variables, but not its password", tpl.ID)
				}
				if d.Name != "" && vars[d.Name] == "" {
					t.Errorf("%s has no variable %s", tpl.ID, d.Name)
				}
				if !slices.Contains(s.Ports, d.Outside.Port) || !strings.Contains(d.Outside.URL, "${{ADDRESS}}") || !s.Runtime.Certificate {
					t.Errorf("%s can't be reached from outside: %+v", tpl.ID, d.Outside)
				}
				if s.Volume == "" || s.Runtime.Folder == "" {
					t.Errorf("%s keeps no data", tpl.ID)
				}
			}
			for _, m := range regexp.MustCompile(`\$([A-Z_]+)`).FindAllStringSubmatch(s.Start, -1) {
				if vars[m[1]] == "" {
					t.Errorf("%s starts with $%s, which it doesn't have", tpl.ID, m[1])
				}
			}
			if s.Runtime.Certificate && !strings.Contains(s.Start, CertificateFolder) {
				t.Errorf("%s gets a certificate it doesn't use", tpl.ID)
			}
		}
	}
	if want := []string{"postgres", "mysql", "mariadb", "redis", "valkey", "mongodb"}; !slices.Equal(ids, want) {
		t.Errorf("templates %v, want %v", ids, want)
	}
}

func TestPasswords(t *testing.T) {
	pg, _ := Get("postgres")
	one, other := pg.Services[0].NewVariables()["POSTGRES_PASSWORD"], pg.Services[0].NewVariables()["POSTGRES_PASSWORD"]
	if one == other || !regexp.MustCompile(`^[A-Za-z0-9]{32}$`).MatchString(one) {
		t.Errorf("passwords %q and %q", one, other)
	}
	if _, ok := pg.Services[0].Variables["POSTGRES_PASSWORD"]; ok {
		t.Error("a password was kept in the catalog")
	}
}

func TestVersion(t *testing.T) {
	pg, _ := Get("postgres")
	if v, ok := pg.Version(""); !ok || v.Series != "18" {
		t.Errorf("default %+v", v)
	}
	if v, ok := pg.Version("17"); !ok || !strings.HasSuffix(v.Image, ":17") {
		t.Errorf("17 is %+v", v)
	}
	if _, ok := pg.Version("9"); ok {
		t.Error("it has a 9")
	}
}
