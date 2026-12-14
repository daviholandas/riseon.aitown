package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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

func updateState(configPath string, fn func(*State) error) error {
	path := StatePath(configPath)
	s, err := LoadState(path)
	if err != nil {
		return err
	}
	if err := fn(&s); err != nil {
		return err
	}
	return SaveState(path, s)
}

// RecordTrust associates a verified SSH fingerprint with its actual endpoint.
// Switching endpoints invalidates previous completion and resume markers.
func RecordTrust(path, role, host, fp string) error {
	return updateState(path, func(s *State) error {
		if s.TrustedHosts == nil {
			s.TrustedHosts = map[string]string{}
		}
		if s.FingerprintsTrusted == nil {
			s.FingerprintsTrusted = map[string]string{}
		}
		if s.TrustedHosts[role] != host || s.FingerprintsTrusted[role] != fp {
			s.WorkerEvidence = ""
			s.WorkerVerifiedAt = 0
			s.Completed = nil
			s.BringUp = ""
			s.DeploymentStep = ""
		}
		s.TrustedHosts[role] = host
		s.FingerprintsTrusted[role] = fp
		return nil
	})
}

// RecordLockdownVerified marks SSH lockdown complete. Only call it after `release check` verified the persisted
// Tailnet-only firewall on both hosts together with the live services and the worker proof.
func RecordLockdownVerified(configPath string) error {
	return updateState(configPath, func(s *State) error {
		if s.Completed == nil {
			s.Completed = map[PhaseID]string{}
		}
		s.Completed[PhaseSecurity] = time.Now().UTC().Format(time.RFC3339)
		return nil
	})
}

// RecordGitOpsRepo stores the credential-free private GitOps repository URL in setup state.
func RecordGitOpsRepo(configPath, repoURL string) error {
	u := strings.TrimSpace(repoURL)
	if !validCredentialFreeRepoURL(u) {
		return errors.New("a credential-free private GitOps URL is required")
	}
	return updateState(configPath, func(s *State) error {
		s.GitOpsRepo = u
		return nil
	})
}

// RecordBackupDrill records the Unix timestamp of the last verified restore drill for role ("hub" or "spoke").
func RecordBackupDrill(configPath, role string, ts int64) error {
	if role != "hub" && role != "spoke" {
		return fmt.Errorf("invalid backup drill role %q", role)
	}
	if ts <= 0 {
		return errors.New("backup drill timestamp must be positive")
	}
	return updateState(configPath, func(s *State) error {
		if s.BackupDrillAt == nil {
			s.BackupDrillAt = map[string]int64{}
		}
		s.BackupDrillAt[role] = ts
		return nil
	})
}
