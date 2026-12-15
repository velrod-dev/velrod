package metrics

import (
	"os/exec"
	"testing"
)

func TestAccessScriptSyntax(t *testing.T) {
	if out, err := exec.Command("bash", "-n", "-c", accessScript).CombinedOutput(); err != nil {
		t.Fatalf("access.sh: %v\n%s", err, out)
	}
}
