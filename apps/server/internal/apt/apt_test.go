package apt

import (
	"os/exec"
	"testing"
)

func TestWaitingRunsTheCommand(t *testing.T) {
	// Here no package manager holds either lock, so the command runs straight away, with its exit status
	for name, wait := range map[string]func(string) string{"dpkg's lock": WaitForLock, "the lists lock": WaitForLists} {
		out, err := exec.CommandContext(t.Context(), "sh", "-c", wait("echo 'it ran'")).CombinedOutput()
		if err != nil || string(out) != "it ran\n" {
			t.Errorf("%s: output %q, err %v", name, out, err)
		}
		if err := exec.CommandContext(t.Context(), "sh", "-c", wait("exit 3")).Run(); err == nil {
			t.Errorf("%s: a failing command succeeded", name)
		}
	}
}
