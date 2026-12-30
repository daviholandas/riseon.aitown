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
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"gopkg.in/yaml.v3"
)

func TestApplyStreamsWithoutWritingAgeKeyToVPS(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	brightFile := filepath.Join(secDir, "bright-core.sops.yaml")
	if err := os.WriteFile(brightFile, []byte("sops-encrypted-bright"), 0o600); err != nil {
		t.Fatal(err)
	}

	sopsStub := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "sops" || len(args) < 2 || args[0] != "-d" {
			t.Fatalf("unexpected sops call: %s %v", name, args)
		}
		if strings.HasSuffix(args[1], "bright-core.sops.yaml") {
			return "HEADSCALE_KEY=secret\n", "", nil
		}
		t.Fatalf("unexpected secret profile %s", filepath.Base(args[1]))
		return "", "", nil
	}

	var streamed []string
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		raw, _ := io.ReadAll(stdin)
		streamed = append(streamed, args[len(args)-1]+" << "+string(raw))
		return "", "", nil
	}

	results, err := Apply(context.Background(), sopsStub, client, "bright", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if len(streamed) != 1 {
		t.Fatalf("expected 1 SSH secret stream, got %d (%v)", len(streamed), streamed)
	}
	if !strings.Contains(streamed[0], "/opt/aitown/nodes/bright/.env") {
		t.Fatalf("unexpected streamed commands: %v", streamed)
	}
	applied := 0
	for _, r := range results {
		if r.Status == "applied" {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("expected 1 applied profile, got %+v", results)
	}
}

func TestApplyConvertsBrightYAMLSecretToDotenv(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "bright-core.sops.yaml"), []byte("encrypted"), 0o600); err != nil {
		t.Fatal(err)
	}

	yamlPayload := `apiVersion: v1
kind: Secret
metadata:
  name: bright-core
type: Opaque
stringData:
  DOMAIN: demo.invalid
  BRIGHT_PUBLIC_IP: 203.0.113.10
  TEST_SPECIAL_VALUE: secret$with#chars
`
	sopsStub := func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return yamlPayload, "", nil
	}
	var streamed string
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, _ []string, stdin io.Reader) (string, string, error) {
		b, _ := io.ReadAll(stdin)
		streamed = string(b)
		return "", "", nil
	}

	results, err := Apply(context.Background(), sopsStub, client, "bright", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if len(results) == 0 || results[0].Status != "applied" {
		t.Fatalf("unexpected results: %+v", results)
	}
	expected := "BRIGHT_PUBLIC_IP=203.0.113.10\nDOMAIN=demo.invalid\nTEST_SPECIAL_VALUE='secret$with#chars'\n"
	if streamed != expected {
		t.Fatalf("expected dotenv output:\n%s\ngot:\n%s", expected, streamed)
	}
}

// Every day-2 operations secret profile must ship a matching, parseable example under secrets/examples/ and
// target the namespace/secret it documents (a drift here silently breaks alerting or backups).
// The Bright compose stack reads its env files from <remote repo>/nodes/bright. Every Bright destination must sit there, and
// Ansible's bright_stack_dir must agree, or secrets land in a directory the stack never reads.
func TestBrightSecretsLandInTheComposeProjectDir(t *testing.T) {
	if config.BrightStackDir != config.RemoteRepoDir+"/nodes/bright" {
		t.Fatalf("BrightStackDir %q is not RemoteRepoDir/nodes/bright (%q)", config.BrightStackDir, config.RemoteRepoDir)
	}
	root := filepath.Join("..", "..")
	dests := []string{HermesGatewayEnvDest}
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

func TestBrightCoreExampleCoversComposeVariables(t *testing.T) {
	root := filepath.Join("..", "..")
	var compose []byte
	for _, file := range []string{"compose.yaml", "compose.factory.yaml"} {
		part, err := os.ReadFile(filepath.Join(root, "nodes", "bright", file))
		if err != nil {
			t.Fatal(err)
		}
		compose = append(compose, part...)
	}
	raw, err := os.ReadFile(filepath.Join(root, "secrets", "examples", "bright-core.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	setByHost := map[string]bool{"DOCKER_GID": true, "BROKER_SOCKET_GID": true}
	for _, m := range regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)`).FindAllStringSubmatch(string(compose), -1) {
		if v := m[1]; !setByHost[v] {
			if _, ok := doc.StringData[v]; !ok {
				t.Errorf("a Bright compose file uses ${%s} but bright-core.example.yaml does not define it", v)
			}
		}
	}
}

func TestDayTwoProfilesHaveExamples(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string]struct{ dest, example string }{
		"bright-backup":             {"/opt/aitown/nodes/bright/backup/.env", "bright-backup.example.yaml"},
		"bright-credential-gateway": {"/opt/aitown/nodes/bright/credential-gateway/.env", "bright-credential-gateway.example.yaml"},
		"bright-hermes-env":         {"/opt/aitown/nodes/bright/hermes/.env", "hermes-runtime.example.yaml"},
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
		if prof.Kind == "bright-env" {
			if _, err := formatBrightEnv(string(raw)); err != nil {
				t.Errorf("%s: example does not format as an env file: %v", name, err)
			}
		}
	}
}

func TestCredentialGatewayProfileDerivesHermesPlaceholdersOnly(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "bright-credential-gateway.sops.yaml"), []byte("encrypted"), 0o600); err != nil {
		t.Fatal(err)
	}
	const realAnthropic = "sk-ant-api03-real-value-0123456789"
	const realTelegram = "123456:real-telegram-token-value"
	payload := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: bright-credential-gateway\nstringData:\n" +
		"  ANTHROPIC_API_KEY: " + realAnthropic + "\n  TELEGRAM_BOT_TOKEN: \"" + realTelegram + "\"\n  OPENAI_API_KEY: \"\"\n"
	sopsStub := func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return payload, "", nil
	}

	streams := map[string]string{}
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		raw, _ := io.ReadAll(stdin)
		streams[args[len(args)-1]] = string(raw)
		return "", "", nil
	}
	if _, err := Apply(context.Background(), sopsStub, client, "bright", repoDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	var gatewayEnv, hermesEnv string
	for cmd, body := range streams {
		switch {
		case strings.Contains(cmd, "/opt/aitown/nodes/bright/credential-gateway/.env"):
			gatewayEnv = body
		case strings.Contains(cmd, HermesGatewayEnvDest):
			hermesEnv = body
		}
	}
	if !strings.Contains(gatewayEnv, "ANTHROPIC_API_KEY="+realAnthropic) || !strings.Contains(gatewayEnv, realTelegram) {
		t.Fatalf("gateway env lacks the real credentials: %q", gatewayEnv)
	}
	if strings.Contains(hermesEnv, realAnthropic) || strings.Contains(hermesEnv, realTelegram) {
		t.Fatalf("Hermes placeholder file contains a real credential: %q", hermesEnv)
	}
	for _, want := range []string{
		"ANTHROPIC_API_KEY=" + CredentialPlaceholder,
		"ANTHROPIC_BASE_URL=" + CredentialGatewayURL + "/anthropic",
		"TELEGRAM_BOT_TOKEN=0:" + CredentialPlaceholder,
	} {
		if !strings.Contains(hermesEnv, want+"\n") {
			t.Errorf("Hermes env missing %q:\n%s", want, hermesEnv)
		}
	}
	// An empty credential disables its route: Hermes must not believe the provider is configured.
	if strings.Contains(hermesEnv, "OPENAI_") || strings.Contains(hermesEnv, "MINIMAX_") || strings.Contains(hermesEnv, "GLM_") {
		t.Errorf("Hermes env advertises an unconfigured provider:\n%s", hermesEnv)
	}
}

func TestCredentialGatewayProfileRejectsUnroutedKeys(t *testing.T) {
	_, err := HermesGatewayEnv("apiVersion: v1\nkind: Secret\nstringData:\n  ANTHROPIC_API_KEY: x\n  UNROUTED_TOKEN: y\n")
	if err == nil || !strings.Contains(err.Error(), "UNROUTED_TOKEN") {
		t.Fatalf("expected rejection of an unrouted key, got %v", err)
	}
}

func TestMiniMaxZaiAndKiloCodeGatewayBindings(t *testing.T) {
	env, err := HermesGatewayEnv("apiVersion: v1\nkind: Secret\nstringData:\n  KILOCODE_API_KEY: kilo-real-key\n  MINIMAX_API_KEY: minimax-real-key\n  ZAI_API_KEY: zai-real-key\n")
	if err != nil {
		t.Fatalf("HermesGatewayEnv: %v", err)
	}
	for _, want := range []string{
		"KILOCODE_API_KEY=" + CredentialPlaceholder,
		"KILOCODE_BASE_URL=" + CredentialGatewayURL + "/kilocode",
		"MINIMAX_API_KEY=" + CredentialPlaceholder,
		"MINIMAX_BASE_URL=" + CredentialGatewayURL + "/minimax/anthropic",
		"ZAI_API_KEY=" + CredentialPlaceholder,
		"GLM_API_KEY=" + CredentialPlaceholder,
		"GLM_BASE_URL=" + CredentialGatewayURL + "/zai/api/coding/paas/v4",
	} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("Hermes env missing %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "kilo-real-key") || strings.Contains(env, "minimax-real-key") || strings.Contains(env, "zai-real-key") {
		t.Errorf("Hermes env contains a real credential:\n%s", env)
	}
}

func TestGatewayBindingsMatchRoutesFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "nodes", "bright", "credential-gateway", "routes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Routes []struct {
			Name          string   `yaml:"name"`
			CredentialEnv string   `yaml:"credential_env"`
			Hosts         []string `yaml:"hosts"`
		} `yaml:"routes"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	routed := map[string]string{}
	aliases := map[string][]string{}
	for _, r := range doc.Routes {
		routed[r.CredentialEnv] = r.Name
		aliases[r.Name] = r.Hosts
	}
	bindings := gatewayBindings
	for _, name := range GatewayCredentialNames() {
		if bindings[name] == nil {
			continue // gateway-only input (the metrics upstream URL)
		}
		route, ok := routed[name]
		if !ok {
			t.Errorf("%s has Hermes placeholders but no gateway route", name)
			continue
		}
		for _, p := range bindings[name] {
			if !strings.HasSuffix(p.key, "_BASE_URL") && !strings.HasSuffix(p.key, "_URL") {
				continue
			}
			ok := strings.HasPrefix(p.value, CredentialGatewayURL+"/"+route)
			for _, alias := range aliases[route] { // a `hosts` alias serves the route at its root
				ok = ok || p.value == "http://"+alias+":8080"
			}
			if !ok {
				t.Errorf("%s=%s does not point at route %q", p.key, p.value, route)
			}
		}
	}
	for env := range routed {
		if _, ok := bindings[env]; !ok {
			t.Errorf("gateway route for %s has no Hermes binding", env)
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
	plain, err := Decrypt(context.Background(), runner, prof.FilePath)
	if err != nil {
		t.Fatalf("real sops Decrypt failed: %v", err)
	}
	if !strings.Contains(plain, "100.64.0.1") {
		t.Fatalf("decrypted profile missing BRIGHT_TAILNET_IP 100.64.0.1:\n%s", plain)
	}
}

func TestApplyBrightCorePreservesHostGIDsWhileOtherProfilesStayPlain(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bright-core.sops.yaml", "bright-backup.sops.yaml"} {
		if err := os.WriteFile(filepath.Join(secDir, name), []byte("enc"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sopsStub := func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		if strings.HasSuffix(args[1], "bright-core.sops.yaml") {
			return "DOMAIN=demo.invalid\n", "", nil
		}
		return "RESTIC_REPOSITORY=s3:https://s3.invalid/bright\n", "", nil
	}

	cmds := map[string]string{}
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		b, _ := io.ReadAll(stdin)
		cmd := args[len(args)-1]
		if strings.Contains(string(b), "DOMAIN=demo.invalid") {
			cmds["bright-core"] = cmd
		} else {
			cmds["bright-backup"] = cmd
		}
		return "", "", nil
	}

	if _, err := Apply(context.Background(), sopsStub, client, "bright", repoDir, false); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	coreCmd := cmds["bright-core"]
	for _, needle := range []string{"getent group docker", "DOCKER_GID=", "BROKER_SOCKET_GID="} {
		if !strings.Contains(coreCmd, needle) {
			t.Fatalf("expected %q in bright-core remote command:\n%s", needle, coreCmd)
		}
	}
	if strings.Contains(cmds["bright-backup"], "DOCKER_GID") || !strings.Contains(cmds["bright-backup"], "umask 077 && cat >") {
		t.Fatalf("unexpected bright-backup remote command:\n%s", cmds["bright-backup"])
	}

	// Execute the generated `sh -c '...'` snippet against a fake getent and temp .env file.
	idx := strings.Index(coreCmd, "sudo sh -c '")
	if idx < 0 {
		t.Fatalf("expected sudo sh -c single-quoted command in %s", coreCmd)
	}
	script := strings.TrimSuffix(coreCmd[idx+len("sudo sh -c '"):], "'")

	tmpHost := t.TempDir()
	binDir := filepath.Join(tmpHost, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGetent := filepath.Join(binDir, "getent")
	if err := os.WriteFile(fakeGetent, []byte("#!/bin/sh\necho 'docker:x:998:'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeEnv := filepath.Join(tmpHost, ".env")
	if err := os.WriteFile(fakeEnv, []byte("OLD=1\nBROKER_SOCKET_GID=10042\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rewritten := strings.ReplaceAll(script, `"/opt/aitown/nodes/bright/.env"`, `"`+fakeEnv+`"`)
	cmd := exec.Command("sh", "-c", rewritten)
	cmd.Env = []string{"PATH=" + binDir + ":" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader("DOMAIN=demo.invalid\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bright-core script failed with existing .env: %v\n%s", err, out)
	}
	got, err := os.ReadFile(fakeEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := "DOMAIN=demo.invalid\nDOCKER_GID=998\nBROKER_SOCKET_GID=10042\n"
	if string(got) != want {
		t.Fatalf("existing .env preserve mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}

	// Fresh .env without prior file defaults BROKER_SOCKET_GID to 10001.
	if err := os.Remove(fakeEnv); err != nil {
		t.Fatal(err)
	}
	cmd2 := exec.Command("sh", "-c", rewritten)
	cmd2.Env = []string{"PATH=" + binDir + ":" + os.Getenv("PATH")}
	cmd2.Stdin = strings.NewReader("DOMAIN=demo.invalid\n")
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("bright-core script failed without prior .env: %v\n%s", err, out)
	}
	got2, err := os.ReadFile(fakeEnv)
	if err != nil {
		t.Fatal(err)
	}
	want2 := "DOMAIN=demo.invalid\nDOCKER_GID=998\nBROKER_SOCKET_GID=10001\n"
	if string(got2) != want2 {
		t.Fatalf("fresh .env default mismatch:\ngot:\n%s\nwant:\n%s", got2, want2)
	}
}

// resolveSecretTestTool turns a mise shim into its executable while the test still has the repository tool config.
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

func TestHermesGatewayEnvKeepsMetricsSecretsInTheGateway(t *testing.T) {
	const token = "secret-read-token"
	const upstream = "https://metrics.internal.example.com"
	env, err := HermesGatewayEnv("stringData:\n  AITOWN_VM_READ_TOKEN: " + token + "\n  AITOWN_VICTORIAMETRICS_UPSTREAM: " + upstream + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env, "AITOWN_VICTORIAMETRICS_URL="+CredentialGatewayURL+"/victoriametrics") {
		t.Fatal("Hermes lacks its gateway metrics endpoint")
	}
	for _, secret := range []string{token, upstream, "_TOKEN="} {
		if strings.Contains(env, secret) {
			t.Fatal("Hermes env exposes gateway-only metrics configuration")
		}
	}
}
