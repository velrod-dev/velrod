package api

import (
	"testing"

	"github.com/velrod-dev/velrod/apps/server/internal/passwords"
)

// The contract's NewPassword states the lengths Hash enforces, so clients read the rule the server keeps.
func TestNewPasswordStatesThePasswordRule(t *testing.T) {
	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	s := spec.Components.Schemas["NewPassword"].Value
	if s.MinLength != passwords.MinLength || s.MaxLength == nil || *s.MaxLength != passwords.MaxLength {
		t.Errorf("NewPassword is %d to %v characters, want %d to %d", s.MinLength, s.MaxLength, passwords.MinLength, passwords.MaxLength)
	}
}
