package apt

import (
	"os/exec"
	"testing"
)

func TestWaitForLockRunsTheCommand(t *testing.T) {
	// Here no package manager holds the lock, so the command runs straight away, with its exit status
	out, err := exec.CommandContext(t.Context(), "sh", "-c", WaitForLock("echo 'it ran'")).CombinedOutput()
	if err != nil || string(out) != "it ran\n" {
		t.Errorf("output %q, err %v", out, err)
	}
	if err := exec.CommandContext(t.Context(), "sh", "-c", WaitForLock("exit 3")).Run(); err == nil {
		t.Error("a failing command succeeded")
	}
}
