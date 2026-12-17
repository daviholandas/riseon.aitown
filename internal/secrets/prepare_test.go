package secrets

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func setupPrepareRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	srcDir := filepath.Join("..", "..", "secrets", "examples")
	dstDir := filepath.Join(repo, "secrets", "examples")
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(srcDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, entry.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func validBootstrapValues() ProfileValues {
	return ProfileValues{
		"hub-credential-gateway": {"OPENAI_API_KEY": "sk-test-openai-token"},
		"spoke-cloudflare":       {"api-token": "cf-dns-token-123456"},
		"spoke-forgejo":          {"email": "ops@acme.test"},
		"spoke-argocd-repo":      {"url": "https://git.acme.test/org/gitops.git", "username": "gitops-ro", "password": "ro-token-value"},
		"spoke-alertmanager":     {"bot_token": "987654321:alert-bot-token_1", "chat_id": "-10099887766"},
		"hub-backup":             {"RESTIC_REPOSITORY": "s3:https://s3.acme.test/hub", "AWS_ACCESS_KEY_ID": "AKIAHUB", "AWS_SECRET_ACCESS_KEY": "hub-secret-key", "AWS_DEFAULT_REGION": "us-east-1"},
		"spoke-backup-forge":     {"RESTIC_REPOSITORY": "s3:https://s3.acme.test/forge", "RESTIC_REPOSITORY_K3S": "s3:https://s3.acme.test/k3s", "AWS_ACCESS_KEY_ID": "AKIAFORGE", "AWS_SECRET_ACCESS_KEY": "forge-secret-key", "AWS_DEFAULT_REGION": "us-east-1"},
		"spoke-backup-ci":        {"RESTIC_REPOSITORY": "s3:https://s3.acme.test/ci", "AWS_ACCESS_KEY_ID": "AKIACI", "AWS_SECRET_ACCESS_KEY": "ci-secret-key", "AWS_DEFAULT_REGION": "us-east-1"},
	}
}

func validFullValues() ProfileValues {
	vals := validBootstrapValues()
	vals["hub-hermes-env"] = map[string]string{
		"AITOWN_FORGEJO_LEAD_TOKEN":     "lead-tok-1",
		"AITOWN_FORGEJO_ENGINEER_TOKEN": "eng-tok-2",
		"AITOWN_FORGEJO_REVIEWER_TOKEN": "rev-tok-3",
	}
	vals["spoke-woodpecker"] = map[string]string{
		"WOODPECKER_FORGEJO_CLIENT": "wp-client-id",
		"WOODPECKER_FORGEJO_SECRET": "wp-client-secret",
	}
	vals["spoke-renovate"] = map[string]string{
		"RENOVATE_TOKEN":            "renovate-forgejo-tok",
		"RENOVATE_GITHUB_COM_TOKEN": "renovate-gh-tok",
	}
	return vals
}

func cloneValues(in ProfileValues) ProfileValues {
	out := make(ProfileValues, len(in))
	for p, kv := range in {
		cp := make(map[string]string, len(kv))
		for k, v := range kv {
			cp[k] = v
		}
		out[p] = cp
	}
	return out
}

func fakeSopsRunner(t *testing.T, recipient string, plainByFile map[string]string) CommandRunner {
	t.Helper()
	return func(_ context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
		if name != "sops" {
			return "", "", fmt.Errorf("unexpected command %s", name)
		}
		if len(args) == 2 && args[0] == "-d" {
			plain, ok := plainByFile[args[1]]
			if !ok {
				return "", "missing", fmt.Errorf("missing plaintext for %s", args[1])
			}
			return plain, "", nil
		}
		var target string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--filename-override" {
				target = args[i+1]
			}
		}
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return "", "", err
		}
		plainByFile[target] = string(raw)
		var doc struct {
			API      string `yaml:"apiVersion"`
			Kind     string
			Metadata map[string]any
			Type     string
			Data     map[string]string `yaml:"stringData"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return "", "", err
		}
		encData := make(map[string]string, len(doc.Data))
		for k, v := range doc.Data {
			encData[k] = "ENC[AES256_GCM,data:" + fmt.Sprintf("%x", len(v)) + "]"
		}
		outDoc := map[string]any{
			"apiVersion": doc.API,
			"kind":       doc.Kind,
			"metadata":   doc.Metadata,
			"type":       doc.Type,
			"stringData": encData,
			"sops": map[string]any{
				"age": []map[string]string{{"recipient": recipient}},
			},
		}
		out, err := yaml.Marshal(outDoc)
		return string(out), "", err
	}
}

func TestMissingProfilesAndFlags(t *testing.T) {
	repo := setupPrepareRepo(t)
	base, err := MissingProfiles(PrepareOptions{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(base) != 14 {
		t.Fatalf("expected 14 missing profiles without cloudflared/hub-core, got %d", len(base))
	}
	for _, item := range base {
		if item.Profile == "hub-core" || item.Profile == "spoke-cloudflared" {
			t.Fatalf("unexpected profile %s in base missing list", item.Profile)
		}
	}

	withCF, err := MissingProfiles(PrepareOptions{Repo: repo, Cloudflared: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(withCF) != 15 {
		t.Fatalf("expected 15 missing profiles with cloudflared, got %d", len(withCF))
	}

	boot, err := MissingProfiles(PrepareOptions{Repo: repo, Bootstrap: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(boot) != 11 {
		t.Fatalf("expected 11 missing profiles in bootstrap mode, got %d", len(boot))
	}
	for _, item := range boot {
		if slices.Contains([]string{"hub-hermes-env", "spoke-woodpecker", "spoke-renovate"}, item.Profile) {
			t.Fatalf("bootstrap mode should defer %s", item.Profile)
		}
	}

	if err := os.WriteFile(filepath.Join(repo, "secrets", "spoke-cloudflare.sops.yaml"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	afterOne, err := MissingProfiles(PrepareOptions{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterOne) != 13 {
		t.Fatalf("expected 13 missing profiles after creating one, got %d", len(afterOne))
	}

	symTarget := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(symTarget, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symTarget, filepath.Join(repo, "secrets", "spoke-grafana.sops.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := MissingProfiles(PrepareOptions{Repo: repo}); err == nil {
		t.Fatal("expected symlink destination to fail closed")
	}
}

func TestPrepareProfilesValidationAndRedaction(t *testing.T) {
	const rec = "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	const sentinel = "SUPER_SECRET_CANARY_XYZ"
	plainMap := map[string]string{}

	cases := []struct {
		name   string
		recip  string
		mutate func(ProfileValues)
	}{
		{
			name:   "missing required key",
			recip:  rec,
			mutate: func(v ProfileValues) { v["spoke-cloudflare"] = map[string]string{} },
		},
		{
			name:   "placeholder replace- value",
			recip:  rec,
			mutate: func(v ProfileValues) { v["spoke-cloudflare"]["api-token"] = "replace-me-" + sentinel },
		},
		{
			name:   "placeholder example.com value",
			recip:  rec,
			mutate: func(v ProfileValues) { v["spoke-forgejo"]["email"] = "admin@example.com" },
		},
		{
			name:   "gateway placeholder rejected",
			recip:  rec,
			mutate: func(v ProfileValues) { v["hub-credential-gateway"]["OPENAI_API_KEY"] = CredentialPlaceholder },
		},
		{
			name:  "duplicate forgejo role tokens",
			recip: rec,
			mutate: func(v ProfileValues) {
				v["hub-hermes-env"]["AITOWN_FORGEJO_ENGINEER_TOKEN"] = v["hub-hermes-env"]["AITOWN_FORGEJO_LEAD_TOKEN"]
			},
		},
		{
			name:  "gitops url with credentials",
			recip: rec,
			mutate: func(v ProfileValues) {
				v["spoke-argocd-repo"]["url"] = "https://user:" + sentinel + "@git.acme.test/org/repo.git"
			},
		},
		{
			name:  "gitops url non-https",
			recip: rec,
			mutate: func(v ProfileValues) {
				v["spoke-argocd-repo"]["url"] = "http://git.acme.test/org/repo.git"
			},
		},
		{
			name:  "alertmanager reuses gateway telegram token",
			recip: rec,
			mutate: func(v ProfileValues) {
				v["hub-credential-gateway"]["TELEGRAM_BOT_TOKEN"] = "12345:" + sentinel
				v["spoke-alertmanager"]["bot_token"] = "12345:" + sentinel
			},
		},
		{
			name:   "alertmanager zero chat_id",
			recip:  rec,
			mutate: func(v ProfileValues) { v["spoke-alertmanager"]["chat_id"] = "0" },
		},
		{
			name:   "alertmanager invalid chat_id",
			recip:  rec,
			mutate: func(v ProfileValues) { v["spoke-alertmanager"]["chat_id"] = sentinel },
		},
		{
			name:   "empty gateway credentials",
			recip:  rec,
			mutate: func(v ProfileValues) { v["hub-credential-gateway"] = map[string]string{} },
		},
		{
			name:   "unexpected profile",
			recip:  rec,
			mutate: func(v ProfileValues) { v["hub-core"] = map[string]string{"KEY": sentinel} },
		},
		{
			name:   "unexpected key inside profile",
			recip:  rec,
			mutate: func(v ProfileValues) { v["spoke-cloudflare"]["extra"] = sentinel },
		},
		{
			name:   "invalid age recipient",
			recip:  "not-an-age-recipient",
			mutate: func(ProfileValues) {},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupPrepareRepo(t)
			vals := cloneValues(validFullValues())
			tc.mutate(vals)
			_, err := PrepareProfiles(context.Background(), fakeSopsRunner(t, rec, plainMap), PrepareOptions{Repo: repo}, tc.recip, vals)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Fatalf("error leaked secret sentinel: %v", err)
			}
		})
	}
}

func TestPrepareProfilesSharedMonitoringTokenAndResume(t *testing.T) {
	const rec = "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	repo := setupPrepareRepo(t)
	plainMap := map[string]string{}
	runner := fakeSopsRunner(t, rec, plainMap)

	created, err := PrepareProfiles(context.Background(), runner, PrepareOptions{Repo: repo, Bootstrap: true}, rec, validBootstrapValues())
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 11 {
		t.Fatalf("expected 11 created profiles, got %d (%v)", len(created), created)
	}

	hubPath := filepath.Join(repo, "secrets", "hub-monitoring.sops.yaml")
	spokePath := filepath.Join(repo, "secrets", "spoke-vmauth.sops.yaml")

	extractToken := func(path, field string) string {
		t.Helper()
		var doc struct {
			Data map[string]string `yaml:"stringData"`
		}
		if err := yaml.Unmarshal([]byte(plainMap[path]), &doc); err != nil {
			t.Fatal(err)
		}
		if field == "hub" {
			return doc.Data["remoteWrite_bearerToken"]
		}
		var cfg struct {
			Users []struct {
				Name     string `yaml:"name"`
				Username string `yaml:"username"`
				Password string `yaml:"password"`
				Token    string `yaml:"bearer_token"`
			}
		}
		if err := yaml.Unmarshal([]byte(doc.Data["auth.yml"]), &cfg); err != nil || len(cfg.Users) != 2 {
			t.Fatalf("invalid vmauth payload: %v", err)
		}
		if cfg.Users[0].Username != "" || cfg.Users[0].Password != "" {
			t.Fatalf("vmauth user entry must not mix username/password with bearer_token: %+v", cfg.Users[0])
		}
		if cfg.Users[1].Name != "hub-reader" || cfg.Users[1].Token == cfg.Users[0].Token || !tokenPattern.MatchString(cfg.Users[1].Token) {
			t.Fatal("vmauth needs a hub-reader user with its own 64-hex token")
		}
		if cfg.Users[0].Name != "hub-metrics" {
			t.Fatalf("vmauth user name = %q, want hub-metrics", cfg.Users[0].Name)
		}
		return cfg.Users[0].Token
	}

	tok := extractToken(hubPath, "hub")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(tok) {
		t.Fatalf("expected 64-hex monitoring token, got %q", tok)
	}
	if got := extractToken(spokePath, "spoke"); got != tok {
		t.Fatalf("hub/spoke monitoring token mismatch: %q vs %q", tok, got)
	}

	// Partial resume from hub-monitoring -> spoke-vmauth.
	if err := os.Remove(spokePath); err != nil {
		t.Fatal(err)
	}
	resumed, err := PrepareProfiles(context.Background(), runner, PrepareOptions{Repo: repo, Bootstrap: true}, rec, ProfileValues{})
	if err != nil {
		t.Fatalf("resume spoke-vmauth failed: %v", err)
	}
	if len(resumed) != 1 || resumed[0] != "spoke-vmauth" {
		t.Fatalf("expected [spoke-vmauth], got %v", resumed)
	}
	if got := extractToken(spokePath, "spoke"); got != tok {
		t.Fatalf("resumed spoke-vmauth token mismatch: %q vs %q", got, tok)
	}

	// Partial resume from spoke-vmauth -> hub-monitoring.
	if err := os.Remove(hubPath); err != nil {
		t.Fatal(err)
	}
	resumed, err = PrepareProfiles(context.Background(), runner, PrepareOptions{Repo: repo, Bootstrap: true}, rec, ProfileValues{})
	if err != nil {
		t.Fatalf("resume hub-monitoring failed: %v", err)
	}
	if len(resumed) != 1 || resumed[0] != "hub-monitoring" {
		t.Fatalf("expected [hub-monitoring], got %v", resumed)
	}
	if got := extractToken(hubPath, "hub"); got != tok {
		t.Fatalf("resumed hub-monitoring token mismatch: %q vs %q", got, tok)
	}

	// Corrupt monitoring recovery fails closed without writing missing counterpart.
	for name, corrupt := range map[string]string{
		"invalid yaml":   "stringData: [broken",
		"non-hex token":  "stringData:\n  auth.yml: |\n    users:\n      - bearer_token: not-64-hex\n",
		"two auth users": "stringData:\n  auth.yml: |\n    users:\n      - bearer_token: " + tok + "\n      - bearer_token: " + tok + "\n",
	} {
		t.Run("corrupt_"+name, func(t *testing.T) {
			saved := plainMap[spokePath]
			plainMap[spokePath] = corrupt
			defer func() { plainMap[spokePath] = saved }()
			_ = os.Remove(hubPath)
			_, err := PrepareProfiles(context.Background(), runner, PrepareOptions{Repo: repo, Bootstrap: true}, rec, ProfileValues{})
			if err == nil || !strings.Contains(err.Error(), "cannot recover the shared monitoring token") {
				t.Fatalf("expected recovery error for %s, got %v", name, err)
			}
			if _, statErr := os.Stat(hubPath); !os.IsNotExist(statErr) {
				t.Fatalf("expected %s not to be created on corrupt resume", hubPath)
			}
		})
	}
}

func TestPrepareProfilesFailClosedAndNoOverwrite(t *testing.T) {
	const rec = "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	t.Run("unencrypted sops output writes nothing", func(t *testing.T) {
		repo := setupPrepareRepo(t)
		badRunner := func(_ context.Context, _ string, _ []string, stdin io.Reader) (string, string, error) {
			b, _ := io.ReadAll(stdin)
			return string(b) + "\nsops:\n  age:\n    - recipient: " + rec + "\n", "", nil
		}
		if _, err := PrepareProfiles(context.Background(), badRunner, PrepareOptions{Repo: repo, Bootstrap: true}, rec, validBootstrapValues()); err == nil {
			t.Fatal("expected unencrypted output to fail")
		}
		entries, err := os.ReadDir(filepath.Join(repo, "secrets"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".sops.yaml") {
				t.Fatalf("unexpected file written on failure: %s", e.Name())
			}
		}
	})

	t.Run("wrong recipient fails closed", func(t *testing.T) {
		repo := setupPrepareRepo(t)
		wrongRunner := fakeSopsRunner(t, "age1otherrecipient00000000000000000000000000000000000000000000", map[string]string{})
		if _, err := PrepareProfiles(context.Background(), wrongRunner, PrepareOptions{Repo: repo, Bootstrap: true}, rec, validBootstrapValues()); err == nil {
			t.Fatal("expected mismatched age recipient to fail")
		}
	})

	t.Run("publishEncrypted refuses overwrite", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "existing.sops.yaml")
		if err := os.WriteFile(dest, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishEncrypted(dest, "new-content"); err == nil {
			t.Fatal("expected publishEncrypted to refuse overwriting existing file")
		}
		got, _ := os.ReadFile(dest)
		if string(got) != "keep-me" {
			t.Fatalf("existing file mutated: %q", string(got))
		}
	})
}

func TestPrepareProfilesRealSopsRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("sops"); err != nil {
		t.Skip("sops unavailable")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen unavailable")
	}
	keyDir := t.TempDir()
	keyFile := filepath.Join(keyDir, "keys.txt")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen failed: %v (%s)", err, string(out))
	}
	rawKey, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	var rec string
	for _, line := range strings.Split(string(rawKey), "\n") {
		if strings.HasPrefix(line, "# public key:") {
			rec = strings.TrimSpace(strings.TrimPrefix(line, "# public key:"))
		}
	}
	if !strings.HasPrefix(rec, "age1") {
		t.Fatalf("missing age public key in %q", string(rawKey))
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	repo := setupPrepareRepo(t)
	created, err := PrepareProfiles(context.Background(), nil, PrepareOptions{Repo: repo, Bootstrap: true}, rec, validBootstrapValues())
	if err != nil {
		t.Fatalf("real sops PrepareProfiles failed: %v", err)
	}
	if len(created) != 11 {
		t.Fatalf("expected 11 created profiles, got %d (%v)", len(created), created)
	}
	for _, name := range created {
		prof, err := FindProfile(repo, name)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(prof.FilePath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %o, want 0600", name, info.Mode().Perm())
		}
		plain, err := Decrypt(context.Background(), nil, prof.FilePath)
		if err != nil {
			t.Fatalf("decrypt %s: %v", name, err)
		}
		if !strings.Contains(plain, "stringData:") {
			t.Fatalf("unexpected decrypted payload for %s", name)
		}
	}
}
