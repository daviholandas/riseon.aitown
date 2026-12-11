package setup

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

const managedHeader = "# DO NOT EDIT: managed by aitown (aitown setup)"

func render(env Env, _ Options) ([]FileChange, error) {
	cfg := env.Config
	if env.ConfigPath != "" && cfg.Domain == "" {
		var err error
		cfg, err = config.Load(env.ConfigPath)
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
	}
	pubPath := config.ExpandTilde(cfg.SSH.KeyPath) + ".pub"
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		return nil, fmt.Errorf("read SSH public key: %w", err)
	}
	pubkey := strings.TrimSpace(string(pub))
	if pubkey == "" {
		return nil, fmt.Errorf("SSH public key is empty")
	}
	agePath := filepath.Join(config.ExpandTilde("~/.config/sops/age"), "keys.txt")
	recipient, err := ageRecipient(agePath)
	if err != nil {
		return nil, err
	}
	tfvars := fmt.Sprintf("%s\ndomain                = %q\nenable_hostinger      = %t\nenable_cloudflare_dns = %t\ncloudflare_zone_id    = %q\npublic_ingress_mode   = %q\ncloudflare_tunnel_id  = %q\npublic_app_subdomains = []\nexpose_node_dns_records = false\nhub_ipv4   = %q\nspoke_ipv4 = %q\nssh_public_key = %q\nadmin_user     = %q\nadmin_uid      = 1000\n",
		managedHeader, cfg.Domain, strings.EqualFold(cfg.Provider.Name, "hostinger"), strings.EqualFold(cfg.DNS.Provider, "cloudflare"), cfg.DNS.ZoneID,
		"tunnel", "", cfg.Hub.Host, cfg.Spoke.Host, pubkey, cfg.Hub.SSHUser)
	sops := fmt.Sprintf("%s\ncreation_rules:\n  - path_regex: secrets/.*\\.sops\\.yaml$\n    encrypted_regex: '^(data|stringData)$'\n    age: %s\n", managedHeader, recipient)
	root := env.RepoRoot
	if root == "" {
		root = "."
	}
	return classify([]FileChange{
		{Path: filepath.Join(root, "terraform", "terraform.tfvars"), Mode: 0o644, Content: []byte(tfvars)},
		{Path: filepath.Join(root, ".sops.yaml"), Mode: 0o644, Content: []byte(sops)},
	})
}

func classify(changes []FileChange) ([]FileChange, error) {
	for i := range changes {
		old, err := os.ReadFile(changes[i].Path)
		if os.IsNotExist(err) {
			changes[i].Action = ActionCreate
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", changes[i].Path, err)
		}
		if bytes.Equal(old, changes[i].Content) {
			changes[i].Action = ActionUnchanged
			continue
		}
		if !bytes.HasPrefix(old, []byte(managedHeader)) {
			changes[i].Action = ActionConflict
		} else {
			changes[i].Action = ActionUpdate
		}
		changes[i].Diff = simpleDiff(string(old), string(changes[i].Content))
	}
	return changes, nil
}

func simpleDiff(old, next string) string {
	if old == next {
		return ""
	}
	return "--- existing\n+++ generated\n-" + strings.ReplaceAll(strings.TrimSuffix(old, "\n"), "\n", "\n-") + "\n+" + strings.ReplaceAll(strings.TrimSuffix(next, "\n"), "\n", "\n+") + "\n"
}

func apply(changes []FileChange, opt Options) error {
	for _, c := range changes {
		if c.Action == ActionConflict && !opt.Force {
			return fmt.Errorf("refusing to overwrite unmanaged file %s", c.Path)
		}
	}
	for _, c := range changes {
		if c.Action == ActionUnchanged {
			continue
		}
		if c.Action == ActionConflict && !opt.Force {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(c.Path), ".aitown-setup-*")
		if err != nil {
			return err
		}
		name := f.Name()
		ok := false
		defer func() {
			if !ok {
				_ = os.Remove(name)
			}
		}()
		if err = f.Chmod(os.FileMode(c.Mode)); err == nil {
			_, err = f.Write(c.Content)
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(name, c.Path)
		}
		if err != nil {
			return fmt.Errorf("write %s: %w", c.Path, err)
		}
		ok = true
	}
	return nil
}

func drift(env Env) ([]FileChange, error) {
	cs, err := render(env, Options{})
	if err != nil {
		return nil, err
	}
	out := cs[:0]
	for _, c := range cs {
		if c.Action != ActionUnchanged {
			out = append(out, c)
		}
	}
	return out, nil
}
