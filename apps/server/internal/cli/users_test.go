package cli

import (
	"regexp"
	"strings"
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/database/databasetest"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// Runs only when VELROD_TEST_DATABASE_URL points at a real database, e.g. the compose one.
func TestPrintResetLink(t *testing.T) {
	pool := databasetest.NewMigrated(t)
	store := users.NewStore(pool)
	first := users.NewFirstAdmin(store)
	if _, err := first.Create(t.Context(), first.Code(), users.New{Email: "ada@example.com", Name: "Ada", Password: "correct horse battery staple"}); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if err := printResetLink(t.Context(), store, &out, " Ada@Example.com ", "https://velrod.example.com:9443/"); err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`(?m)^https://velrod\.example\.com:9443/reset#([A-Za-z0-9_-]{43})$`).FindStringSubmatch(out.String())
	if link == nil || !strings.Contains(out.String(), "Ada (ada@example.com)") {
		t.Fatalf("output:\n%s", out.String())
	}
	// The link opens the reset it made
	if reset, err := store.OpenReset(t.Context(), link[1]); err != nil || reset.User.Email != "ada@example.com" {
		t.Fatalf("OpenReset = %+v, %v", reset, err)
	}

	if err := printResetLink(t.Context(), store, &out, "bo@example.com", defaultURL); err == nil || !strings.Contains(err.Error(), "no one has an account with the email bo@example.com") {
		t.Fatalf("an email with no account: %v", err)
	}
}

func TestLinkBase(t *testing.T) {
	for base, want := range map[string]string{
		"https://localhost:8443":       "https://localhost:8443",
		"https://velrod.example.com/":  "https://velrod.example.com",
		"https://example.com/velrod/":  "https://example.com/velrod",
		"http://localhost:8443":        "",
		"localhost:8443":               "",
		"https://":                     "",
		"https://example.com/?a=b":     "",
		"https://example.com/#section": "",
	} {
		got, err := linkBase(base)
		if (want == "") != (err != nil) || got != want {
			t.Errorf("linkBase(%q) = %q, %v, want %q", base, got, err, want)
		}
	}
}
