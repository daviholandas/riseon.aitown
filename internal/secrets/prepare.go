package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Preparation exposes field names only. The hub-core profile has a separate
// first-run flow which derives its values from the operator configuration.
type Preparation struct {
	Profile   string   `json:"profile"`
	Required  []string `json:"required,omitempty"`
	OneOrMore []string `json:"one_or_more,omitempty"`
	Generated []string `json:"generated,omitempty"`
}

type PrepareOptions struct {
	Repo                   string
	Cloudflared, Bootstrap bool
}

type profileSpec struct {
	template            string
	required, generated []string
}

var profileSpecs = map[string]profileSpec{
	"hub-hermes-env":         {"hermes-runtime", []string{"AITOWN_FORGEJO_LEAD_TOKEN", "AITOWN_FORGEJO_ENGINEER_TOKEN", "AITOWN_FORGEJO_REVIEWER_TOKEN"}, []string{"HERMES_DASHBOARD_PASSWORD"}},
	CredentialGatewayProfile: {"hub-credential-gateway", nil, nil},
	"spoke-cloudflare":       {"cloudflare-dns", []string{"api-token"}, nil},
	"spoke-forgejo":          {"forgejo-admin", []string{"email"}, []string{"password"}},
	"spoke-woodpecker":       {"woodpecker-secrets", []string{"WOODPECKER_FORGEJO_CLIENT", "WOODPECKER_FORGEJO_SECRET"}, []string{"WOODPECKER_AGENT_SECRET"}},
	"spoke-grafana":          {"grafana-admin", nil, []string{"admin-password"}},
	"spoke-argocd-repo":      {"spoke-argocd-repo", []string{"url", "username", "password"}, nil},
	"spoke-renovate":         {"renovate-token", []string{"RENOVATE_TOKEN", "RENOVATE_GITHUB_COM_TOKEN"}, nil},
	"spoke-cloudflared":      {"cloudflared-tunnel", []string{"token"}, nil},
	"hub-monitoring":         {"hub-monitoring", nil, []string{"remoteWrite_bearerToken"}},
	"hub-backup":             {"hub-backup", []string{"RESTIC_REPOSITORY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION"}, []string{"RESTIC_PASSWORD"}},
	"spoke-alertmanager":     {"spoke-alertmanager", []string{"bot_token", "chat_id"}, nil},
	"spoke-vmauth":           {"spoke-vmauth", nil, []string{"bearer_token"}},
	"spoke-backup-forge":     {"spoke-backup-forge", []string{"RESTIC_REPOSITORY", "RESTIC_REPOSITORY_K3S", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION"}, []string{"RESTIC_PASSWORD"}},
	"spoke-backup-ci":        {"spoke-backup-ci", []string{"RESTIC_REPOSITORY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION"}, []string{"RESTIC_PASSWORD"}},
}

func MissingProfiles(opts PrepareOptions) ([]Preparation, error) {
	items := []Preparation{}
	dir := filepath.Join(opts.Repo, "secrets")
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errors.New("missing or unsafe secrets directory")
	}
	for _, p := range Catalog(opts.Repo) {
		// Optional profiles (the Factory Housekeeper) are opt-in: never prepared by the wizards, only imported.
		if p.Optional || p.Name == "hub-core" || (p.Name == "spoke-cloudflared" && !opts.Cloudflared) {
			continue
		}
		if opts.Bootstrap && (p.Name == "hub-hermes-env" || p.Name == "spoke-woodpecker" || p.Name == "spoke-renovate") {
			continue
		}
		if info, err := os.Lstat(p.FilePath); err == nil && info.Mode().IsRegular() {
			continue
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("unsafe destination for %s", p.Name)
		}
		spec, ok := profileSpecs[p.Name]
		if !ok {
			return nil, fmt.Errorf("no preparation rules for %s", p.Name)
		}
		item := Preparation{Profile: p.Name, Required: slices.Clone(spec.required), Generated: slices.Clone(spec.generated)}
		if p.Name == CredentialGatewayProfile {
			item.OneOrMore = GatewayCredentialNames()
		}
		items = append(items, item)
	}
	return items, nil
}

type ProfileValues map[string]map[string]string

func validatePreparation(items []Preparation, values ProfileValues) error {
	allowed := make(map[string]bool)
	for _, p := range items {
		allowed[p.Profile] = true
		v := values[p.Profile]
		for k, val := range v {
			if !slices.Contains(p.Required, k) && !slices.Contains(p.OneOrMore, k) && !forgejoImportKey(p.Profile, k) {
				return fmt.Errorf("unexpected input for %s", p.Profile)
			}
			if strings.TrimSpace(val) == "" || strings.ContainsAny(val, "\r\n\x00") || strings.Contains(val, "replace-") || strings.Contains(val, "example.com") || val == CredentialPlaceholder {
				return fmt.Errorf("invalid input for %s.%s", p.Profile, k)
			}
		}
		if len(p.OneOrMore) > 0 && len(v) == 0 {
			return fmt.Errorf("supply at least one credential for %s", p.Profile)
		}
		for _, k := range p.Required {
			if v[k] == "" {
				return fmt.Errorf("missing %s.%s", p.Profile, k)
			}
		}
		switch p.Profile {
		case "hub-hermes-env":
			if (v[importOrgKey] != "" || v[importTokenKey] != "") && (v[importOrgKey] != importOrg || v[importTokenKey] == "") {
				return fmt.Errorf("supply both Forgejo import settings for %s", importOrg)
			}
			seen := map[string]bool{}
			for key, value := range v {
				if key == importOrgKey {
					continue
				}
				if seen[value] {
					return errors.New("use separate Forgejo credentials per role")
				}
				seen[value] = true
			}
		case "spoke-argocd-repo":
			u, err := url.Parse(v["url"])
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" {
				return errors.New("use a credential-free HTTPS GitOps repository URL")
			}
		case "spoke-alertmanager":
			id, err := strconv.ParseInt(v["chat_id"], 10, 64)
			if err != nil || id == 0 || !telegramBot.MatchString(v["bot_token"]) || v["bot_token"] == values[CredentialGatewayProfile]["TELEGRAM_BOT_TOKEN"] {
				return errors.New("supply a dedicated alerting bot token and numeric chat ID")
			}
		}
	}
	for name := range values {
		if !allowed[name] {
			return errors.New("unexpected or already provisioned profile")
		}
	}
	return nil
}

var telegramBot = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)
var tokenPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func randomHex() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// When resuming a partially prepared pair, recover the other end's token.
func monitoringToken(ctx context.Context, run CommandRunner, repo string, items []Preparation) (string, error) {
	var hub, spoke bool
	for _, p := range items {
		hub = hub || p.Profile == "hub-monitoring"
		spoke = spoke || p.Profile == "spoke-vmauth"
	}
	if hub == spoke {
		if hub {
			return randomHex(), nil
		}
		return "", nil
	}
	other := "hub-monitoring"
	if hub {
		other = "spoke-vmauth"
	}
	prof, _ := FindProfile(repo, other)
	raw, err := Decrypt(ctx, run, prof.FilePath)
	var doc struct {
		Data map[string]string `yaml:"stringData"`
	}
	invalid := errors.New("cannot recover the shared monitoring token from the existing profile")
	if err != nil || yaml.Unmarshal([]byte(raw), &doc) != nil {
		return "", invalid
	}
	token := doc.Data["remoteWrite_bearerToken"]
	if hub {
		var config struct {
			Users []struct {
				Name  string
				Token string `yaml:"bearer_token"`
			}
		}
		if yaml.Unmarshal([]byte(doc.Data["auth.yml"]), &config) != nil {
			return "", invalid
		}
		for _, u := range config.Users {
			if u.Name == "hub-metrics" {
				token = u.Token
			}
		}
	}
	if !tokenPattern.MatchString(token) {
		return "", invalid
	}
	return token, nil
}

func renderProfile(repo string, p Profile, v map[string]string, token string) ([]byte, error) {
	spec := profileSpecs[p.Name]
	raw, err := os.ReadFile(filepath.Join(repo, "secrets", "examples", spec.template+".example.yaml"))
	invalid := fmt.Errorf("invalid or missing template for %s", p.Name)
	var doc struct {
		API      string `yaml:"apiVersion"`
		Kind     string
		Metadata struct {
			Name      string
			Namespace string            `yaml:"namespace,omitempty"`
			Labels    map[string]string `yaml:"labels,omitempty"`
		}
		Type string
		Data map[string]string `yaml:"stringData"`
	}
	if err != nil || yaml.Unmarshal(raw, &doc) != nil || doc.API != "v1" || doc.Kind != "Secret" || doc.Type != "Opaque" || len(doc.Data) == 0 {
		return nil, invalid
	}
	if p.Target == "spoke" && doc.Metadata.Namespace+"/"+doc.Metadata.Name != p.RemoteDest {
		return nil, invalid
	}
	switch p.Name {
	case "hub-monitoring":
		doc.Data["remoteWrite_bearerToken"] = token
	case "spoke-vmauth":
		doc.Data["auth.yml"] = strings.Replace(doc.Data["auth.yml"], "replace-random-64-hex-token", token, 1)
		// The read user's token is independent; the operator copies it into hub-credential-gateway.
		doc.Data["auth.yml"] = strings.Replace(doc.Data["auth.yml"], "replace-random-64-hex-read-token", randomHex(), 1)
		if !strings.Contains(doc.Data["auth.yml"], token) {
			return nil, invalid
		}
	case "spoke-alertmanager":
		alert := doc.Data["alertmanager.yaml"]
		if !strings.Contains(alert, "123456789:replace-dedicated-alerting-bot-token") || !strings.Contains(alert, "chat_id: -1001234567890") {
			return nil, invalid
		}
		id, _ := strconv.ParseInt(v["chat_id"], 10, 64)
		alert = strings.Replace(alert, "123456789:replace-dedicated-alerting-bot-token", v["bot_token"], 1)
		doc.Data["alertmanager.yaml"] = strings.Replace(alert, "chat_id: -1001234567890", "chat_id: "+strconv.FormatInt(id, 10), 1)
	case CredentialGatewayProfile:
		doc.Data = v
	default:
		for _, key := range spec.generated {
			if _, ok := doc.Data[key]; !ok {
				return nil, invalid
			}
			doc.Data[key] = randomHex()
		}
		for k, val := range v {
			if _, ok := doc.Data[k]; !ok && !forgejoImportKey(p.Name, k) {
				return nil, invalid
			}
			doc.Data[k] = val
		}
	}
	for _, val := range doc.Data {
		if strings.Contains(val, "replace-") || strings.Contains(val, "example.com") || val == "" {
			return nil, invalid
		}
	}
	plain, err := yaml.Marshal(doc)
	if err != nil {
		return nil, invalid
	}
	return plain, nil
}

// PrepareProfiles generates and encrypts in memory before publishing any files.
// A link is atomic and fails if another process created the destination first.
func PrepareProfiles(ctx context.Context, run CommandRunner, opts PrepareOptions, recipient string, values ProfileValues) ([]string, error) {
	items, err := MissingProfiles(opts)
	if err != nil {
		return nil, err
	}
	if err := validatePreparation(items, values); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(recipient, "age1") || strings.ContainsAny(recipient, ", \t\n\r") {
		return nil, errors.New("invalid age recipient")
	}
	if run == nil {
		run = defaultRunner
	}
	token, err := monitoringToken(ctx, run, opts.Repo, items)
	if err != nil {
		return nil, err
	}
	ciphertexts := map[string]string{}
	for _, item := range items {
		p, _ := FindProfile(opts.Repo, item.Profile)
		plain, err := renderProfile(opts.Repo, p, values[p.Name], token)
		if err != nil {
			return nil, err
		}
		out, _, err := run(ctx, "sops", []string{"encrypt", "--filename-override", p.FilePath, "--input-type", "yaml", "--output-type", "yaml", "--encrypted-regex", "^(data|stringData)$", "--age", recipient}, bytes.NewReader(plain))
		var enc struct {
			Data map[string]string `yaml:"stringData"`
			Sops struct{ Age []struct{ Recipient string } }
		}
		if err != nil || yaml.Unmarshal([]byte(out), &enc) != nil || len(enc.Sops.Age) != 1 || enc.Sops.Age[0].Recipient != recipient || len(enc.Data) == 0 {
			return nil, fmt.Errorf("cannot encrypt %s", p.Name)
		}
		for _, value := range enc.Data {
			if !strings.HasPrefix(value, "ENC[AES256_GCM,") {
				return nil, fmt.Errorf("unencrypted output for %s", p.Name)
			}
		}
		ciphertexts[p.Name] = out
	}
	created := []string{}
	for _, item := range items {
		p, _ := FindProfile(opts.Repo, item.Profile)
		if err := publishEncrypted(p.FilePath, ciphertexts[p.Name]); err != nil {
			return created, fmt.Errorf("cannot create %s without overwriting existing files", p.Name)
		}
		created = append(created, p.Name)
	}
	return created, nil
}

func publishEncrypted(path, ciphertext string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".prepare-*.sops.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(ciphertext)
	if err := f.Close(); err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	return os.Link(f.Name(), path)
}
