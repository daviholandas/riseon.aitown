package setup

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"gopkg.in/yaml.v3"
)

// encryptDoc writes doc (plaintext) to a 0700 temp dir, encrypts it into the profile with the local age recipient
// and always removes the plaintext. Errors never carry values.
func encryptDoc(ctx context.Context, runner secrets.CommandRunner, profile secrets.Profile, keysFile string, doc map[string]any) error {
	b, err := yaml.Marshal(doc)
	if err != nil {
		return errors.New("serialize the secret profile")
	}
	dir, err := os.MkdirTemp("", "aitown-profile-")
	if err != nil {
		return errors.New("prepare the secret profile")
	}
	defer os.RemoveAll(dir)
	if err = os.Chmod(dir, 0o700); err != nil {
		return errors.New("prepare the secret profile")
	}
	src := filepath.Join(dir, "plain.yaml")
	if err = os.WriteFile(src, b, 0o600); err != nil {
		return errors.New("prepare the secret profile")
	}
	recipient, err := AgeRecipient(keysFile)
	if err != nil {
		return errors.New("read the age public recipient")
	}
	if err = secrets.EncryptFile(ctx, runner, profile, src, recipient); err != nil {
		return errors.New("encrypt the secret profile")
	}
	return nil
}

func dataEntries(doc map[string]any) (map[string]any, error) {
	for _, k := range []string{"stringData", "data"} {
		if m, ok := doc[k].(map[string]any); ok {
			return m, nil
		}
	}
	return nil, errors.New("the secret profile has no data or stringData")
}

// UpdateProfileValues changes only the named entries of an encrypted profile and re-encrypts it.
func UpdateProfileValues(ctx context.Context, runner secrets.CommandRunner, profile secrets.Profile, keysFile string, kv map[string]string) error {
	plain, err := secrets.Decrypt(ctx, runner, profile.FilePath)
	if err != nil {
		return errors.New("decrypt the secret profile")
	}
	var doc map[string]any
	if err = yaml.Unmarshal([]byte(plain), &doc); err != nil {
		return errors.New("parse the secret profile")
	}
	entries, err := dataEntries(doc)
	if err != nil {
		return err
	}
	changed := false
	for k, v := range kv {
		if entries[k] != v {
			changed = true
			entries[k] = v
		}
	}
	if !changed {
		return nil
	}
	return encryptDoc(ctx, runner, profile, keysFile, doc)
}

func ageKeysFile(deps RunnerDeps) string {
	return filepath.Join(deps.HomeDir, ".config", "sops", "age", "keys.txt")
}

func updateHubCore(ctx context.Context, deps RunnerDeps, repoRoot string, kv map[string]string) error {
	prof, err := secrets.FindProfile(repoRoot, "hub-core")
	if err != nil {
		return err
	}
	if _, err = os.Stat(prof.FilePath); err != nil {
		return errors.New("the hub-core secrets do not exist yet")
	}
	return UpdateProfileValues(ctx, deps.SecretsRunner, prof, ageKeysFile(deps), kv)
}

// initHubCore creates the hub-core profile from the example, deriving what config knows, generating passwords and
// taking only the operator-specific values from the form. It refuses to overwrite an existing profile.
func (r *actionRunner) initHubCore(ctx context.Context, cfg config.Config, v map[string]string, emit func(Event)) (string, error) {
	prof, err := secrets.FindProfile(r.env.RepoRoot, "hub-core")
	if err != nil {
		return "", err
	}
	if _, err = os.Stat(prof.FilePath); err == nil {
		return "", errors.New("the hub-core secrets already exist; they are not overwritten")
	}
	raw, err := os.ReadFile(filepath.Join(r.env.RepoRoot, "secrets", "examples", "hub-core.example.yaml"))
	if err != nil {
		return "", errors.New("the hub-core example template is missing")
	}
	var doc map[string]any
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		return "", errors.New("the hub-core example template is invalid")
	}
	entries, err := dataEntries(doc)
	if err != nil {
		return "", err
	}
	emit(Event{Step: "Generate passwords", Line: "Generating Komodo credentials…"})
	gen := map[string]string{}
	for _, k := range []string{"KOMODO_JWT_SECRET", "KOMODO_DATABASE_PASSWORD"} {
		if gen[k], err = randomSecret(24); err != nil {
			return "", err
		}
	}
	generatedAdmin := v["komodo_admin_password"] == ""
	if generatedAdmin {
		if gen["KOMODO_INIT_ADMIN_PASSWORD"], err = randomSecret(16); err != nil {
			return "", err
		}
	} else {
		gen["KOMODO_INIT_ADMIN_PASSWORD"] = v["komodo_admin_password"]
	}
	set := map[string]string{
		"DOMAIN":                             cfg.Domain,
		"INTERNAL_DOMAIN":                    cfg.InternalDomain,
		"AITOWN_FORGEJO_URL":                 cfg.Forge.URL,
		"AITOWN_WOODPECKER_URL":              "https://ci." + cfg.InternalDomain,
		"CLOUDFLARE_DNS_API_TOKEN":           v["cloudflare_dns_token"],
		"AITOWN_IMAGE_PREFIX":                v["image_prefix"],
		"AITOWN_REPOSITORY":                  v["repository"],
		"AITOWN_HERMES_DIGEST":               v["digest_hermes"],
		"AITOWN_SANDBOX_BROKER_DIGEST":       v["digest_sandbox_broker"],
		"AITOWN_SANDBOX_EGRESS_PROXY_DIGEST": v["digest_egress_proxy"],
		"AITOWN_SANDBOX_BASE_DIGEST":         v["digest_sandbox_base"],
		"AITOWN_CREDENTIAL_GATEWAY_DIGEST":   v["digest_credential_gateway"],
	}
	// Optional keys, written only when both are given: the Housekeeper is opt-in, and without them compose keeps its
	// never-pullable placeholder and the broker's housekeeper profile stays disabled.
	if (v["digest_housekeeper"] == "") != (v["digest_housekeeper_hub"] == "") {
		return "", errors.New("set both Housekeeper digests or neither")
	}
	if v["digest_housekeeper"] != "" {
		set["AITOWN_HOUSEKEEPER_DIGEST"] = v["digest_housekeeper"]
		set["AITOWN_HOUSEKEEPER_HUB_DIGEST"] = v["digest_housekeeper_hub"]
	}
	if ip := net.ParseIP(cfg.Hub.Host); ip != nil && ip.To4() != nil {
		set["HUB_PUBLIC_IP"] = cfg.Hub.Host
	} else {
		return "", errors.New("the Hub address must be an IPv4 address to create its secrets")
	}
	for k, val := range gen {
		set[k] = val
	}
	for k, val := range set {
		if val == "" {
			return "", fmt.Errorf("missing value for %s", k)
		}
		entries[k] = val
	}
	emit(Event{Step: "Encrypt", Line: "Encrypting the hub-core profile with your age key…"})
	if err = encryptDoc(ctx, r.deps.SecretsRunner, prof, ageKeysFile(r.deps), doc); err != nil {
		return "", err
	}
	msg := "Hub secrets created and encrypted"
	if generatedAdmin {
		msg += "; read the generated Komodo admin password with: sops -d secrets/hub-core.sops.yaml"
	}
	return msg, nil
}
