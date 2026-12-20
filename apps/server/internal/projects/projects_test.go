package projects

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

func TestNamespaceFor(t *testing.T) {
	for name, want := range map[string]string{
		"Acme Store":            "acme-store-production",
		"  Café Olé! ":          "cafe-ole-production",
		"--A--B--":              "a-b-production",
		"api_v2.internal":       "api-v2-internal-production",
		"日本":                    "project-production",
		strings.Repeat("a", 70): strings.Repeat("a", 52) + "-production",
		// Cut where a hyphen would end the label
		strings.Repeat("a", 51) + " b": strings.Repeat("a", 51) + "-production",
	} {
		if got := NamespaceFor(name); got != want || !validation.IsDNSLabel(got) {
			t.Errorf("NamespaceFor(%q) = %q, want %q", name, got, want)
		}
	}
}

func fields(err error) []string {
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		return nil
	}
	var names []string
	for _, f := range invalid.Fields {
		names = append(names, f.Field)
	}
	return names
}

func TestNewNormalize(t *testing.T) {
	n, err := New{Name: "  Acme Store ", Description: " The shop "}.normalize()
	if err != nil || n.Name != "Acme Store" || n.Description != "The shop" || n.Namespace != "acme-store-production" {
		t.Fatalf("normalize = %+v, %v", n, err)
	}
	for _, c := range []struct {
		n    New
		want []string
	}{
		{New{Name: " "}, []string{"name"}},
		{New{Name: strings.Repeat("x", 51)}, []string{"name"}},
		{New{Name: "Two\nlines"}, []string{"name"}},
		{New{Name: "Shop", Description: strings.Repeat("x", 281)}, []string{"description"}},
		{New{Name: "Shop", Description: "Two\nlines"}, []string{"description"}},
		{New{Name: "Shop", Namespace: "Shop_NS"}, []string{"namespace"}},
		{New{Name: "Shop", Namespace: "kube-shop"}, []string{"namespace"}},
		{New{Name: "Shop", Namespace: "default"}, []string{"namespace"}},
		{New{Name: "Shop", Namespace: "velrod-system"}, []string{"namespace"}},
		{New{Name: "", Namespace: "-x"}, []string{"name", "namespace"}},
	} {
		if _, err := c.n.normalize(); !slices.Equal(fields(err), c.want) {
			t.Errorf("%+v: invalid fields %v, want %v", c.n, fields(err), c.want)
		}
	}
	if n, err := (New{Name: "Shop", Namespace: " shop "}).normalize(); err != nil || n.Namespace != "shop" {
		t.Errorf("a namespace given: %+v, %v", n, err)
	}
}

func TestChangeNormalize(t *testing.T) {
	name, blank, long := " Shop ", "", strings.Repeat("x", 281)
	c, err := Change{Name: &name}.normalize()
	if err != nil || *c.Name != "Shop" || c.Description != nil {
		t.Fatalf("normalize = %+v, %v", c, err)
	}
	if _, err := (Change{Name: &blank, Description: &long}).normalize(); !slices.Equal(fields(err), []string{"name", "description"}) {
		t.Errorf("invalid fields %v", fields(err))
	}
}
