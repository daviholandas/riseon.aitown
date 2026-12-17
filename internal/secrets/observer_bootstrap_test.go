package secrets

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHermesGatewayEnvKeepsObserverSecretsInTheGateway(t *testing.T) {
	env, err := HermesGatewayEnv("stringData:\n  AITOWN_OBSERVER_TOKEN: secret-observer-token\n  AITOWN_OBSERVER_CA: c2VjcmV0LWNh\n  AITOWN_VM_READ_TOKEN: secret-read-token\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AITOWN_OBSERVER_URL=" + CredentialGatewayURL + "/kube", "AITOWN_VICTORIAMETRICS_URL=" + CredentialGatewayURL + "/victoriametrics"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, secret := range []string{"secret-observer-token", "c2VjcmV0LWNh", "secret-read-token", "_TOKEN="} {
		if strings.Contains(env, secret) {
			t.Errorf("Hermes env leaks %s", secret)
		}
	}
	for _, name := range GatewayCredentialNames() {
		if _, ok := observerBindings[name]; ok {
			t.Errorf("%s is provisioned, the operator must not be prompted for it", name)
		}
	}
}

func TestEnsureVMReader(t *testing.T) {
	writer := strings.Repeat("a", 64)
	auth := "users:\n  - name: hub-metrics\n    bearer_token: \"" + writer + "\"\n    url_map:\n      - src_paths: [/api/v1/write]\n        url_prefix: http://vmsingle-vm.monitoring.svc:8429/\n"
	out, token, added, err := ensureVMReader(auth)
	if err != nil || !added || token == writer || !tokenPattern.MatchString(token) {
		t.Fatalf("add reader: added=%v err=%v", added, err)
	}
	if !strings.Contains(out, "/api/v1/write") || !strings.Contains(out, "/api/v1/query") || !strings.Contains(out, writer) {
		t.Fatal("writer must be preserved and reader limited to instant queries")
	}
	if _, _, _, err := ensureVMReader(strings.Replace(out, "/api/v1/query", "/api/v1/write", 1)); err == nil {
		t.Fatal("an existing reader with write access must be refused")
	}
	again, token2, added2, err := ensureVMReader(out)
	if err != nil || added2 || token2 != token || again != out {
		t.Fatal("rerun must reuse the reader token")
	}
	if _, _, _, err := ensureVMReader(strings.Replace(out, token, writer, 1)); err == nil {
		t.Fatal("reader sharing the writer token must be refused")
	}
}

func TestBootstrapObserverRealSops(t *testing.T) {
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " unavailable")
		}
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	recipient := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "Public key: "))
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	repo := setupPrepareRepo(t)
	write := func(name, plain string) string {
		path := filepath.Join(repo, "secrets", name+".sops.yaml")
		enc, stderr, err := defaultRunner(context.Background(), "sops", []string{"encrypt", "--filename-override", path, "--input-type", "yaml",
			"--output-type", "yaml", "--encrypted-regex", "^(data|stringData)$", "--age", recipient}, strings.NewReader(plain))
		if err != nil {
			t.Fatal(stderr, err)
		}
		if err := os.WriteFile(path, []byte(enc), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	gwPath := write(CredentialGatewayProfile, "apiVersion: v1\nkind: Secret\nstringData:\n  OPENAI_API_KEY: sk-existing-operator-key\n")
	vmPath := write("spoke-vmauth", "apiVersion: v1\nkind: Secret\nstringData:\n  auth.yml: |\n    users:\n      - name: hub-metrics\n        bearer_token: "+strings.Repeat("a", 64)+"\n")

	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	token := header + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1900000000}`)) + ".signature"
	opts := BootstrapObserverOptions{Repo: repo, RunSpoke: func(_ context.Context, command string) (string, error) {
		if command == observerTokenCommand {
			return token + "\n", nil
		}
		return ca, nil
	}}

	rep, err := BootstrapObserver(context.Background(), opts)
	if err != nil || !rep.ReadUserAdded || rep.TokenExpires == "" {
		t.Fatalf("bootstrap: %+v %v", rep, err)
	}
	for _, path := range []string{gwPath, vmPath} {
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), token) || strings.Contains(string(raw), "hub-reader") || strings.Contains(string(raw), "sk-existing") {
			t.Fatalf("%s holds plaintext", filepath.Base(path))
		}
	}
	gwPlain, err := Decrypt(context.Background(), nil, gwPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sk-existing-operator-key", token, ca, "AITOWN_VM_READ_TOKEN"} {
		if !strings.Contains(gwPlain, want) {
			t.Error("gateway profile lost or missed a value")
		}
	}
	rep, err = BootstrapObserver(context.Background(), opts)
	if err != nil || rep.ReadUserAdded {
		t.Fatalf("rerun must rotate only the gateway profile: %+v %v", rep, err)
	}

	// A failing Spoke changes nothing and reports no command output.
	before, _ := os.ReadFile(gwPath)
	opts.RunSpoke = func(context.Context, string) (string, error) {
		return "partial-secret", errors.New("leaky partial-secret")
	}
	if _, err := BootstrapObserver(context.Background(), opts); err == nil || strings.Contains(err.Error(), "partial-secret") {
		t.Fatalf("unexpected error: %v", err)
	}
	if after, _ := os.ReadFile(gwPath); string(after) != string(before) {
		t.Fatal("failed bootstrap modified the profile")
	}
}
