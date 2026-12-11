package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"gopkg.in/yaml.v3"
)

func statePath(configPath string) string {
	return filepath.Join(filepath.Dir(config.ResolvePath(configPath)), "setup-state.yaml")
}

func loadState(path string) (State, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("read setup state: %w", err)
	}
	var st State
	if err := yaml.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("parse setup state: %w", err)
	}
	if st.Version == 0 {
		st.Version = 1
	}
	return st, nil
}

func saveState(path string, st State) error {
	st.Version = 1
	b, err := yaml.Marshal(st)
	if err != nil {
		return err
	}
	if strings.Contains(string(b), "AGE-SECRET-KEY-") {
		return fmt.Errorf("setup state contains forbidden secret material")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".aitown-state-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		return fmt.Errorf("write setup state: %w", err)
	}
	return nil
}
