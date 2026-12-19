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
	hubFile := filepath.Join(secDir, "hub-core.sops.yaml")
	spokeFile := filepath.Join(secDir, "spoke-cloudflare.sops.yaml")
	if err := os.WriteFile(hubFile, []byte("sops-encrypted-hub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spokeFile, []byte("sops-encrypted-spoke"), 0o600); err != nil {
		t.Fatal(err)
	}

	sopsStub := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "sops" || len(args) < 2 || args[0] != "-d" {
			t.Fatalf("unexpected sops call: %s %v", name, args)
		}
		if strings.HasSuffix(args[1], "hub-core.sops.yaml") {
			return "HEADSCALE_KEY=secret\n", "", nil
		}
		return "apiVersion: v1\nkind: Secret\nmetadata:\n  name: cloudflare-api-token\n", "", nil
	}

	var streamed []string
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		raw, _ := io.ReadAll(stdin)
		streamed = append(streamed, args[len(args)-1]+" << "+string(raw))
		return "", "", nil
	}

	results, err := Apply(context.Background(), sopsStub, client, "all", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if len(streamed) != 2 {
		t.Fatalf("expected 2 SSH secret streams, got %d (%v)", len(streamed), streamed)
	}
	if !strings.Contains(streamed[0], "/opt/aitown/hub/.env") || !strings.Contains(streamed[1], "kubectl apply -f -") {
		t.Fatalf("unexpected streamed commands: %v", streamed)
	}
	applied := 0
	for _, r := range results {
		if r.Status == "applied" {
			applied++
		}
	}
	if applied != 2 {
		t.Fatalf("expected 2 applied profiles, got %+v", results)
	}
}

func TestApplyConvertsHubYAMLSecretToDotenv(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "hub-core.sops.yaml"), []byte("encrypted"), 0o600); err != nil {
		t.Fatal(err)
	}

	yamlPayload := `apiVersion: v1
kind: Secret
metadata:
  name: hub-core
type: Opaque
stringData:
  DOMAIN: demo.invalid
  HUB_PUBLIC_IP: 203.0.113.10
  KOMODO_PASSKEY: secret$with#chars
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

	results, err := Apply(context.Background(), sopsStub, client, "hub", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if len(results) == 0 || results[0].Status != "applied" {
		t.Fatalf("unexpected results: %+v", results)
	}
	expected := "DOMAIN=demo.invalid\nHUB_PUBLIC_IP=203.0.113.10\nKOMODO_PASSKEY='secret$with#chars'\n"
	if streamed != expected {
		t.Fatalf("expected dotenv output:\n%s\ngot:\n%s", expected, streamed)
	}
}

// Every day-2 operations secret profile must ship a matching, parseable example under secrets/examples/ and
// target the namespace/secret it documents (a drift here silently breaks alerting or backups).
// The Hub compose stack reads its env files from <remote repo>/hub. Every Hub destination must sit there, and
// Ansible's hub_stack_dir must agree, or secrets land in a directory the stack never reads.
func TestHubSecretsLandInTheComposeProjectDir(t *testing.T) {
	if config.HubStackDir != config.RemoteRepoDir+"/hub" {
		t.Fatalf("HubStackDir %q is not RemoteRepoDir/hub (%q)", config.HubStackDir, config.RemoteRepoDir)
	}
	root := filepath.Join("..", "..")
	dests := []string{HermesGatewayEnvDest}
	for _, p := range Catalog(root) {
		if p.Target == "hub" {
			dests = append(dests, p.RemoteDest)
		}
	}
	for _, d := range dests {
		if !strings.HasPrefix(d, config.HubStackDir+"/") {
			t.Errorf("hub destination %s is outside %s", d, config.HubStackDir)
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, "ansible", "group_vars", "all.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var vars struct {
		HubStackDir string `yaml:"hub_stack_dir"`
	}
	if err := yaml.Unmarshal(raw, &vars); err != nil {
		t.Fatal(err)
	}
	if vars.HubStackDir != config.HubStackDir {
		t.Errorf("ansible hub_stack_dir = %q, want %q", vars.HubStackDir, config.HubStackDir)
	}
}

// Argo CD only reads a repository Secret that carries its label, and argocd-repo-server may reach Git hosts on 443
// only (spoke/policies/network-policies.yaml), so the overlay credential must be an HTTPS one.
func TestArgoCDRepoExampleIsAnHTTPSRepositorySecret(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "secrets", "examples", "spoke-argocd-repo.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Metadata struct {
			Labels map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Metadata.Labels["argocd.argoproj.io/secret-type"] != "repository" {
		t.Error("missing label argocd.argoproj.io/secret-type: repository")
	}
	for _, k := range []string{"type", "url", "username", "password"} {
		if doc.StringData[k] == "" {
			t.Errorf("stringData.%s is empty", k)
		}
	}
	if !strings.HasPrefix(doc.StringData["url"], "https://") {
		t.Errorf("url %q must be HTTPS", doc.StringData["url"])
	}
}

// `secrets apply` replaces hub/.env with the hub-core profile, so its template must carry every variable
// hub/compose.yaml interpolates, except the two `aitown setup --role hub` writes from the host.
func TestHubCoreExampleCoversComposeVariables(t *testing.T) {
	root := filepath.Join("..", "..")
	compose, err := os.ReadFile(filepath.Join(root, "hub", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "secrets", "examples", "hub-core.example.yaml"))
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
	// Opt-in Factory Housekeeper settings: compose gives each a default (or leaves the feature disabled when unset),
	// and the two digests are optional commented keys in the example so a Hub without the housekeeper needs none.
	for _, v := range []string{"AITOWN_HOUSEKEEPER_DIGEST", "AITOWN_HOUSEKEEPER_HUB_DIGEST", "HOUSEKEEPER_BROKER_SOCKET_GID", "HOUSEKEEPER_MODEL", "HOUSEKEEPER_FALLBACK_MODEL", "HOUSEKEEPER_FORGE_REPO"} {
		setByHost[v] = true
	}
	for _, m := range regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)`).FindAllStringSubmatch(string(compose), -1) {
		if v := m[1]; !setByHost[v] {
			if _, ok := doc.StringData[v]; !ok {
				t.Errorf("hub/compose.yaml uses ${%s} but hub-core.example.yaml does not define it", v)
			}
		}
	}
}

func TestDayTwoProfilesHaveExamples(t *testing.T) {
	root := filepath.Join("..", "..")
	want := map[string]struct{ dest, example string }{
		"hub-monitoring":         {"/opt/aitown/hub/monitoring/.env", "hub-monitoring.example.yaml"},
		"hub-backup":             {"/opt/aitown/hub/backup/.env", "hub-backup.example.yaml"},
		"hub-credential-gateway": {"/opt/aitown/hub/credential-gateway/.env", "hub-credential-gateway.example.yaml"},
		"hub-hermes-env":         {"/opt/aitown/hub/hermes/.env", "hermes-runtime.example.yaml"},
		"spoke-alertmanager":     {"monitoring/alertmanager-config", "spoke-alertmanager.example.yaml"},
		"spoke-vmauth":           {"monitoring/vmauth-ingest-config", "spoke-vmauth.example.yaml"},
		"spoke-backup-forge":     {"forge/backup-restic", "spoke-backup-forge.example.yaml"},
		"spoke-backup-ci":        {"ci/backup-restic", "spoke-backup-ci.example.yaml"},
		"spoke-argocd-repo":      {"argocd/aitown-gitops-repo", "spoke-argocd-repo.example.yaml"},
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
		if prof.Kind == "hub-env" {
			if _, err := formatHubEnv(string(raw)); err != nil {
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
	if err := os.WriteFile(filepath.Join(secDir, "hub-credential-gateway.sops.yaml"), []byte("encrypted"), 0o600); err != nil {
		t.Fatal(err)
	}
	const realAnthropic = "sk-ant-api03-real-value-0123456789"
	const realTelegram = "123456:real-telegram-token-value"
	payload := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: hub-credential-gateway\nstringData:\n" +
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
	if _, err := Apply(context.Background(), sopsStub, client, "hub", repoDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	var gatewayEnv, hermesEnv string
	for cmd, body := range streams {
		switch {
		case strings.Contains(cmd, "/opt/aitown/hub/credential-gateway/.env"):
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
	_, err := HermesGatewayEnv("apiVersion: v1\nkind: Secret\nstringData:\n  ANTHROPIC_API_KEY: x\n  AITOWN_FORGEJO_ENGINEER_TOKEN: y\n")
	if err == nil || !strings.Contains(err.Error(), "AITOWN_FORGEJO_ENGINEER_TOKEN") {
		t.Fatalf("expected rejection of an unrouted key, got %v", err)
	}
	// The retired Kilo Code gateway has no route: a leftover key must fail the apply, never sit unused.
	_, err = HermesGatewayEnv("apiVersion: v1\nkind: Secret\nstringData:\n  KILOCODE_API_KEY: x\n")
	if err == nil || !strings.Contains(err.Error(), "KILOCODE_API_KEY") {
		t.Fatalf("expected rejection of the retired KILOCODE_API_KEY, got %v", err)
	}
}

func TestMiniMaxAndZaiGatewayBindings(t *testing.T) {
	env, err := HermesGatewayEnv("apiVersion: v1\nkind: Secret\nstringData:\n  MINIMAX_API_KEY: minimax-real-key\n  ZAI_API_KEY: zai-real-key\n")
	if err != nil {
		t.Fatalf("HermesGatewayEnv: %v", err)
	}
	for _, want := range []string{
		"MINIMAX_API_KEY=" + CredentialPlaceholder,
		"MINIMAX_BASE_URL=" + CredentialGatewayURL + "/minimax/anthropic",
		"ZAI_API_KEY=" + CredentialPlaceholder,
		"GLM_API_KEY=" + CredentialPlaceholder,
		"GLM_BASE_URL=" + CredentialGatewayURL + "/zai/api/paas/v4",
	} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("Hermes env missing %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "minimax-real-key") || strings.Contains(env, "zai-real-key") {
		t.Errorf("Hermes env contains a real credential:\n%s", env)
	}
}

// migrationEnvNames collects every string leaf of a route's migration policy, however it is nested.
func migrationEnvNames(node any) []string {
	switch v := node.(type) {
	case string:
		return []string{v}
	case map[string]any:
		var out []string
		for _, child := range v {
			out = append(out, migrationEnvNames(child)...)
		}
		return out
	}
	return nil
}

func TestGatewayBindingsMatchRoutesFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "hub", "credential-gateway", "routes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Routes []struct {
			Name          string         `yaml:"name"`
			CredentialEnv string         `yaml:"credential_env"`
			Hosts         []string       `yaml:"hosts"`
			Migration     map[string]any `yaml:"migration"`
		} `yaml:"routes"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	routed := map[string]string{}
	aliases := map[string][]string{}
	for _, r := range doc.Routes {
		routed[r.CredentialEnv] = r.Name
		for _, env := range migrationEnvNames(r.Migration) { // every env named by the migration policy belongs to this route
			routed[env] = r.Name
		}
		aliases[r.Name] = r.Hosts
	}
	bindings := map[string][]envPair{}
	for _, m := range []map[string][]envPair{gatewayBindings, observerBindings, importBindings} {
		for k, v := range m {
			bindings[k] = v
		}
	}
	for _, name := range sortedKeys(gatewayBindings, observerBindings, importBindings) {
		if bindings[name] == nil {
			continue // gateway-only input (the observer CA)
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
	if err := os.WriteFile(src, []byte("apiVersion: v1\nkind: Secret\nstringData:\n  HUB_TAILNET_IP: 100.64.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	prof := Profile{
		Name:     "hub-core",
		FilePath: filepath.Join(repo, "secrets", "hub-core.sops.yaml"),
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
	if err := os.WriteFile(src, []byte("apiVersion: v1\nkind: Secret\nstringData:\n  HUB_TAILNET_IP: \"100.64.0.1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prof := Profile{
		Name:     "hub-core",
		FilePath: filepath.Join(repo, "secrets", "hub-core.sops.yaml"),
	}
	if err := EncryptFile(context.Background(), nil, prof, src, rec); err != nil {
		t.Fatalf("real sops EncryptFile failed from outside-repo source: %v", err)
	}
	encRaw, err := os.ReadFile(prof.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encRaw), "ENC[AES256_GCM,") || strings.Contains(string(encRaw), "100.64.0.1") {
		t.Fatalf("expected encrypted payload in %s, got:\n%s", prof.FilePath, string(encRaw))
	}
	plain, err := Decrypt(context.Background(), nil, prof.FilePath)
	if err != nil {
		t.Fatalf("real sops Decrypt failed: %v", err)
	}
	if !strings.Contains(plain, "100.64.0.1") {
		t.Fatalf("decrypted profile missing HUB_TAILNET_IP 100.64.0.1:\n%s", plain)
	}
}

func TestApplyBatchesMultipleSpokeProfilesIntoSingleSSHCall(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	files := []string{"spoke-cloudflare.sops.yaml", "spoke-forgejo.sops.yaml", "spoke-backup-ci.sops.yaml"}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(secDir, f), []byte("encrypted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	manifests := map[string]string{
		"spoke-cloudflare.sops.yaml": "---\r\napiVersion: v1\r\nkind: Secret\r\nmetadata:\r\n  name: cloudflare-api-token\r\n  namespace: cert-manager\r\nstringData:\r\n  api-token: tok\r\n",
		"spoke-forgejo.sops.yaml":    "apiVersion: v1\nkind: Secret\nmetadata:\n  name: forgejo-admin\n  namespace: forge\nstringData:\n  username: admin\n\n---\n",
		"spoke-backup-ci.sops.yaml":  "apiVersion: v1\nkind: Secret\nmetadata:\n  name: backup-restic\n  namespace: ci\nstringData:\n  RESTIC_PASSWORD: pw\n",
	}
	sopsStub := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "sops" || len(args) < 2 || args[0] != "-d" {
			t.Fatalf("unexpected sops call: %s %v", name, args)
		}
		base := filepath.Base(args[1])
		body, ok := manifests[base]
		if !ok {
			t.Fatalf("unexpected secret file %s", base)
		}
		return body, "", nil
	}

	var calls int
	var streamed string
	var remoteCmd string
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		calls++
		b, err := io.ReadAll(stdin)
		if err != nil {
			t.Fatal(err)
		}
		streamed = string(b)
		remoteCmd = args[len(args)-1]
		return "", "", nil
	}

	results, err := Apply(context.Background(), sopsStub, client, "spoke", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 batched SSH call, got %d", calls)
	}
	if remoteCmd != "sudo k3s kubectl apply -f -" {
		t.Fatalf("unexpected remote command %q", remoteCmd)
	}

	type k8sDoc struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
	}
	var docs []k8sDoc
	dec := yaml.NewDecoder(strings.NewReader(streamed))
	for {
		var doc k8sDoc
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode batched YAML: %v\npayload:\n%s", err, streamed)
		}
		docs = append(docs, doc)
	}
	if len(docs) != 3 {
		t.Fatalf("expected 3 YAML documents, got %d:\n%s", len(docs), streamed)
	}
	wantNames := map[string]bool{"cloudflare-api-token": false, "forgejo-admin": false, "backup-restic": false}
	for _, d := range docs {
		if d.Kind != "Secret" {
			t.Fatalf("unexpected Kind %q", d.Kind)
		}
		if _, ok := wantNames[d.Metadata.Name]; !ok {
			t.Fatalf("unexpected Secret name %q", d.Metadata.Name)
		}
		wantNames[d.Metadata.Name] = true
	}
	for name, seen := range wantNames {
		if !seen {
			t.Fatalf("missing Secret %q in batched YAML", name)
		}
	}

	wantProfiles := map[string]bool{"spoke-cloudflare": false, "spoke-forgejo": false, "spoke-backup-ci": false}
	for _, r := range results {
		if _, ok := wantProfiles[r.Profile]; ok {
			if r.Status != "applied" {
				t.Fatalf("profile %s status = %q, want applied", r.Profile, r.Status)
			}
			wantProfiles[r.Profile] = true
		}
	}
	for prof, applied := range wantProfiles {
		if !applied {
			t.Fatalf("missing applied result for %s: %+v", prof, results)
		}
	}
}

func TestApplyHubCorePreservesHostGIDsWhileOtherProfilesStayPlain(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hub-core.sops.yaml", "hub-backup.sops.yaml"} {
		if err := os.WriteFile(filepath.Join(secDir, name), []byte("enc"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sopsStub := func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		if strings.HasSuffix(args[1], "hub-core.sops.yaml") {
			return "DOMAIN=demo.invalid\n", "", nil
		}
		return "RESTIC_REPOSITORY=s3:https://s3.invalid/hub\n", "", nil
	}

	cmds := map[string]string{}
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		b, _ := io.ReadAll(stdin)
		cmd := args[len(args)-1]
		if strings.Contains(string(b), "DOMAIN=demo.invalid") {
			cmds["hub-core"] = cmd
		} else {
			cmds["hub-backup"] = cmd
		}
		return "", "", nil
	}

	if _, err := Apply(context.Background(), sopsStub, client, "hub", repoDir, false); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	coreCmd := cmds["hub-core"]
	for _, needle := range []string{"getent group docker", "DOCKER_GID=", "BROKER_SOCKET_GID="} {
		if !strings.Contains(coreCmd, needle) {
			t.Fatalf("expected %q in hub-core remote command:\n%s", needle, coreCmd)
		}
	}
	if strings.Contains(cmds["hub-backup"], "DOCKER_GID") || !strings.Contains(cmds["hub-backup"], "umask 077 && cat >") {
		t.Fatalf("unexpected hub-backup remote command:\n%s", cmds["hub-backup"])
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

	rewritten := strings.ReplaceAll(script, `"/opt/aitown/hub/.env"`, `"`+fakeEnv+`"`)
	cmd := exec.Command("sh", "-c", rewritten)
	cmd.Env = []string{"PATH=" + binDir + ":" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader("DOMAIN=demo.invalid\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hub-core script failed with existing .env: %v\n%s", err, out)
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
		t.Fatalf("hub-core script failed without prior .env: %v\n%s", err, out)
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
