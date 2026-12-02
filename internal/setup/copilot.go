package setup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const copilotHooks = `{
  "version": 1,
  "hooks": {
    "sessionStart": [{"type": "command", "bash": "yesmem copilot-hook sessionStart", "timeoutSec": 30}],
    "agentStop": [{"type": "command", "bash": "yesmem copilot-hook agentStop", "timeoutSec": 30}],
    "sessionEnd": [{"type": "command", "bash": "yesmem copilot-hook sessionEnd", "timeoutSec": 30}]
  }
}
`

func CopilotHome() (string, error) {
	if dir := os.Getenv("COPILOT_HOME"); dir != "" {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" {
			return "", fmt.Errorf("COPILOT_HOME must be an absolute non-root directory")
		}
		return filepath.Clean(dir), nil
	}
	home, err := UserHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".copilot"), nil
}

// ConfigureCopilotHooks manages only our dedicated file, never other hook sources.
func ConfigureCopilotHooks(install bool) error {
	root, err := CopilotHome()
	if err != nil {
		return err
	}
	path := filepath.Join(root, "hooks", "yesmem.json")
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("not a regular hook file: %q", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, []byte(copilotHooks)) {
			return fmt.Errorf("leaving modified hook file %q untouched", path)
		}
		if !install {
			return os.Remove(path)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !install {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(copilotHooks)
	return errors.Join(err, f.Close())
}
