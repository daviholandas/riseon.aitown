package secrets

import (
	"context"
	"io"
	"os"
	"path/filepath"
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
	if strings.Contains(hermesEnv, "OPENAI_") || strings.Contains(hermesEnv, "KILOCODE_") {
		t.Errorf("Hermes env advertises an unconfigured provider:\n%s", hermesEnv)
	}
}

func TestCredentialGatewayProfileRejectsUnroutedKeys(t *testing.T) {
	_, err := HermesGatewayEnv("apiVersion: v1\nkind: Secret\nstringData:\n  ANTHROPIC_API_KEY: x\n  AITOWN_FORGEJO_ENGINEER_TOKEN: y\n")
	if err == nil || !strings.Contains(err.Error(), "AITOWN_FORGEJO_ENGINEER_TOKEN") {
		t.Fatalf("expected rejection of an unrouted key, got %v", err)
	}
}

func TestGatewayBindingsMatchRoutesFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "hub", "credential-gateway", "routes.yaml"))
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
	for _, name := range GatewayCredentialNames() {
		route, ok := routed[name]
		if !ok {
			t.Errorf("%s has Hermes placeholders but no gateway route", name)
			continue
		}
		for _, p := range gatewayBindings[name] {
			if !strings.HasSuffix(p.key, "_BASE_URL") && !strings.HasSuffix(p.key, "_API_URL") {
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
		if _, ok := gatewayBindings[env]; !ok {
			t.Errorf("gateway route for %s has no Hermes binding", env)
		}
	}
}
