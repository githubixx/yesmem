package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopilotHooksOwnership(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COPILOT_HOME", dir)
	path := filepath.Join(dir, "hooks", "yesmem.json")
	for _, install := range []bool{true, true, false, false, true} {
		if err := ConfigureCopilotHooks(install); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte("custom"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, install := range []bool{true, false} {
		if err := ConfigureCopilotHooks(install); err == nil {
			t.Fatal("expected conflict")
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "custom" {
		t.Fatalf("modified hooks not preserved: %q, %v", got, err)
	}
}
