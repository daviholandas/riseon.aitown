package secrets

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"gopkg.in/yaml.v3"
)

// Every day-2 operations secret profile must ship a matching, parseable example under secrets/examples/ and
// target the namespace/secret it documents (a drift here silently breaks alerting or backups).
// The Bright compose stack reads its env files from <remote repo>/nodes/bright. Every Bright destination must sit there, and
// Ansible's bright_stack_dir must agree, or secrets land in a directory the stack never reads.
func TestBrightSecretsLandInTheComposeProjectDir(t *testing.T) {
	if config.BrightStackDir != config.RemoteRepoDir+"/nodes/bright" {
		t.Fatalf("BrightStackDir %q is not RemoteRepoDir/nodes/bright (%q)", config.BrightStackDir, config.RemoteRepoDir)
	}
	root := filepath.Join("..", "..")
	var dests []string
	for _, p := range Catalog(root) {
		if p.Target == "bright" {
			dests = append(dests, p.RemoteDest)
		}
	}
	for _, d := range dests {
		if !strings.HasPrefix(d, config.BrightStackDir+"/") {
			t.Errorf("bright destination %s is outside %s", d, config.BrightStackDir)
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, "ansible", "group_vars", "all.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var vars struct {
		BrightStackDir string `yaml:"bright_stack_dir"`
	}
	if err := yaml.Unmarshal(raw, &vars); err != nil {
		t.Fatal(err)
	}
	if vars.BrightStackDir != config.BrightStackDir {
		t.Errorf("ansible bright_stack_dir = %q, want %q", vars.BrightStackDir, config.BrightStackDir)
	}
}

func TestBrightEnvExampleCoversRequiredComposeVariables(t *testing.T) {
	root := filepath.Join("..", "..")
	var compose []byte
	for _, file := range []string{"compose.yaml", "compose.factory.yaml"} {
		part, err := os.ReadFile(filepath.Join(root, "nodes", "bright", file))
		if err != nil {
			t.Fatal(err)
		}
		compose = append(compose, part...)
	}
	raw, err := os.ReadFile(filepath.Join(root, "nodes", "bright", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*):\?`).FindAllStringSubmatch(string(compose), -1) {
		if !strings.Contains("\n"+string(raw), "\n"+m[1]+"=") {
			t.Errorf("a Bright compose file requires ${%s} but .env.example does not define it", m[1])
		}
	}
}

func TestDayTwoProfilesHaveExamples(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string]struct{ dest, example string }{
		"bright-backup":             {"/opt/aitown/nodes/bright/backup/.env", "bright-backup.example.yaml"},
		"bright-credential-gateway": {"/opt/aitown/nodes/bright/credential-gateway/.env", "bright-credential-gateway.example.yaml"},
	}
	for name, w := range want {
		prof, err := FindProfile(root, name)
		if err != nil {
			t.Fatalf("profile %s: %v", name, err)
		}
		if prof.RemoteDest != w.dest {
			t.Errorf("%s: RemoteDest = %q, want %q", name, prof.RemoteDest, w.dest)
		}
		raw, err := os.ReadFile(filepath.Join(root, "secrets", "examples", w.example))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var doc struct {
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			StringData map[string]string `yaml:"stringData"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.StringData) == 0 {
			t.Fatalf("%s: example is not a Secret with stringData (%v)", name, err)
		}
		if prof.Kind == "k8s-manifest" && doc.Metadata.Namespace+"/"+doc.Metadata.Name != prof.RemoteDest {
			t.Errorf("%s: example is %s/%s, profile says %s", name, doc.Metadata.Namespace, doc.Metadata.Name, prof.RemoteDest)
		}
	}
}

func TestEncryptFilePassesFilenameOverride(t *testing.T) {
	tmpDir := t.TempDir()
	src := filepath.Join(tmpDir, "plain.yaml")
	if err := os.WriteFile(src, []byte("apiVersion: v1\nkind: Secret\nstringData:\n  BRIGHT_TAILNET_IP: 100.64.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	prof := Profile{
		Name:     "bright-core",
		FilePath: filepath.Join(repo, "secrets", "bright-core.sops.yaml"),
	}
	const recip = "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	var gotName string
	var gotArgs []string
	runner := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		gotName = name
		gotArgs = append([]string(nil), args...)
		return "ENC[AES256_GCM,data:ok]", "", nil
	}
	if err := EncryptFile(context.Background(), runner, prof, src, recip); err != nil {
		t.Fatalf("EncryptFile failed: %v", err)
	}
	if gotName != "sops" {
		t.Fatalf("expected sops binary, got %q", gotName)
	}
	joined := " " + strings.Join(gotArgs, " ") + " "
	for _, want := range []string{
		" --encrypt ",
		" --filename-override " + prof.FilePath + " ",
		" --encrypted-regex ^(data|stringData)$ ",
		" --age " + recip + " ",
		" " + src + " ",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("sops args missing %q in %v", strings.TrimSpace(want), gotArgs)
		}
	}
	data, err := os.ReadFile(prof.FilePath)
	if err != nil || string(data) != "ENC[AES256_GCM,data:ok]" {
		t.Fatalf("unexpected written profile content: %q (err=%v)", string(data), err)
	}
}

func TestEncryptFileRealSopsMatchesCreationRuleFromTempSource(t *testing.T) {
	// Resolve the tools before changing into the independent SOPS configuration directory.
	sops := resolveSecretTestTool(t, "sops")
	ageKeygen := resolveSecretTestTool(t, "age-keygen")
	runner := func(ctx context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		return defaultRunner(ctx, sops, args, stdin)
	}
	keyDir := t.TempDir()
	keyFile := filepath.Join(keyDir, "keys.txt")
	if out, err := exec.Command(ageKeygen, "-o", keyFile).CombinedOutput(); err != nil {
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
		t.Fatalf("missing age public key")
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	repo := t.TempDir()
	sopsCfg := "creation_rules:\n  - path_regex: secrets/.*\\.sops\\.yaml$\n    encrypted_regex: '^(data|stringData)$'\n    age: " + rec + "\n"
	if err := os.WriteFile(filepath.Join(repo, ".sops.yaml"), []byte(sopsCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "secrets"), 0o750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "plain.yaml")
	if err := os.WriteFile(src, []byte("apiVersion: v1\nkind: Secret\nstringData:\n  BRIGHT_TAILNET_IP: \"100.64.0.1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prof := Profile{
		Name:     "bright-core",
		FilePath: filepath.Join(repo, "secrets", "bright-core.sops.yaml"),
	}
	if err := EncryptFile(context.Background(), runner, prof, src, rec); err != nil {
		t.Fatalf("real sops EncryptFile failed from outside-repo source: %v", err)
	}
	encRaw, err := os.ReadFile(prof.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encRaw), "ENC[AES256_GCM,") || strings.Contains(string(encRaw), "100.64.0.1") {
		t.Fatalf("expected encrypted payload in %s, got:\n%s", prof.FilePath, string(encRaw))
	}
	plain, _, err := runner(context.Background(), "sops", []string{"-d", prof.FilePath}, nil)
	if err != nil {
		t.Fatalf("real sops Decrypt failed: %v", err)
	}
	if !strings.Contains(plain, "100.64.0.1") {
		t.Fatalf("decrypted profile missing BRIGHT_TAILNET_IP 100.64.0.1:\n%s", plain)
	}
}

func resolveSecretTestTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s is required for the SOPS round trip: %v", name, err)
	}
	if filepath.Base(filepath.Dir(path)) != "shims" {
		return path
	}
	out, err := exec.Command("mise", "which", name).Output()
	resolved := strings.TrimSpace(string(out))
	if err != nil || !filepath.IsAbs(resolved) {
		t.Fatalf("resolve mise executable for %s: %v", name, err)
	}
	return resolved
}
