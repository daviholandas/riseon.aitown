package secrets

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPrivateImportCredentialBoundary(t *testing.T) {
	token := "github_pat_" + strings.Repeat("x", 40)
	importer := strings.Repeat("b", 40)
	fields := map[string]string{"AITOWN_IMPORT_GITHUB_TOKEN": token, "AITOWN_IMPORT_GITHUB_REPOSITORIES": "owner/project", "AITOWN_FORGEJO_IMPORT_TOKEN": importer, "AITOWN_FORGEJO_IMPORT_ORG": "factory"}
	raw, _ := yaml.Marshal(map[string]any{"stringData": fields})
	env, err := HermesGatewayEnv(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env, "AITOWN_FORGEJO_IMPORT_GATEWAY_URL="+CredentialGatewayURL+"/forgejo-import") {
		t.Fatal("gateway URL missing")
	}
	for _, value := range []string{token, importer, "owner/project", "AITOWN_IMPORT_GITHUB_TOKEN=", "AITOWN_FORGEJO_IMPORT_TOKEN="} {
		if strings.Contains(env, value) {
			t.Fatal("source or importer credential/policy reached Hermes")
		}
	}
	delete(fields, "AITOWN_FORGEJO_IMPORT_TOKEN")
	raw, _ = yaml.Marshal(map[string]any{"stringData": fields})
	if _, err := HermesGatewayEnv(string(raw)); err == nil {
		t.Fatal("partial import configuration must fail closed")
	}
}

func TestBootstrapImportRealSops(t *testing.T) {
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " unavailable")
		}
	}
	key := filepath.Join(t.TempDir(), "keys.txt")
	out, err := exec.Command("age-keygen", "-o", key).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	recipient := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "Public key: "))
	t.Setenv("SOPS_AGE_KEY_FILE", key)
	repo := setupPrepareRepo(t)
	write := func(name string, fields map[string]string) string {
		path := filepath.Join(repo, "secrets", name+".sops.yaml")
		raw, _ := yaml.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret", "stringData": fields})
		enc, _, err := defaultRunner(context.Background(), "sops", []string{"encrypt", "--filename-override", path, "--input-type", "yaml", "--output-type", "yaml", "--encrypted-regex", "^(data|stringData)$", "--age", recipient}, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(enc), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	gateway := write(CredentialGatewayProfile, map[string]string{"OPENAI_API_KEY": "keep-existing"})
	hermes := write("hub-hermes", map[string]string{"AITOWN_FORGEJO_IMPORT_ORG": "factory", "AITOWN_FORGEJO_IMPORT_TOKEN": strings.Repeat("b", 40)})
	before, _ := os.ReadFile(hermes)
	token := "github_pat_" + strings.Repeat("x", 40)
	names, err := BootstrapImport(context.Background(), nil, repo, []string{"Owner/Project", "owner/project"}, token)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "owner/project" {
		t.Fatal("allowlist not normalized")
	}
	after, _ := os.ReadFile(hermes)
	if string(before) != string(after) {
		t.Fatal("Hermes credential profile changed")
	}
	encrypted, _ := os.ReadFile(gateway)
	if strings.Contains(string(encrypted), token) || strings.Contains(string(encrypted), "keep-existing") {
		t.Fatal("plaintext written")
	}
	plain, err := Decrypt(context.Background(), nil, gateway)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plain, "keep-existing") || !strings.Contains(plain, token) {
		t.Fatal("gateway fields lost")
	}
	for _, repos := range [][]string{nil, {"owner/*"}, {"https://github.com/owner/project"}, {"owner/repo.git"}} {
		if _, err := BootstrapImport(context.Background(), nil, repo, repos, token); err == nil {
			t.Fatal("invalid source allowlist accepted")
		}
	}
	report, _ := json.Marshal(names)
	if strings.Contains(string(report), token) {
		t.Fatal("credential in report")
	}
}
