package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOmpLoginStoresGatewayKeyWithoutClaude(t *testing.T) {
	tmp := t.TempDir()
	fakeKey := "fake-local-key"
	cmd := exec.Command("bash", "../login.sh", "omp")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+tmp)
	cmd.Stdin = strings.NewReader(fakeKey + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("login.sh omp failed: %v: %s", err, out)
	}
	if strings.Contains(string(out), fakeKey) {
		t.Fatal("login.sh omp must never print the key")
	}
	sanitized := strings.ReplaceAll(string(out), tmp, "")
	if strings.Contains(strings.ToLower(sanitized), "anthropic") || strings.Contains(strings.ToLower(sanitized), "claude") {
		t.Fatalf("login.sh omp must not reference Claude/Anthropic: %s", out)
	}
	secretFile := filepath.Join(tmp, "aitown", "omp-gateway.env")
	info, err := os.Stat(secretFile)
	if err != nil {
		t.Fatalf("secret file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode = %o, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("read secret file: %v", err)
	}
	if string(data) != "ZAI_API_KEY="+fakeKey+"\n" {
		t.Fatalf("unexpected secret file content")
	}

	// logout.sh omp removes the key file after REMOVE confirmation.
	outCmd := exec.Command("bash", "../logout.sh", "omp")
	outCmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+tmp)
	outCmd.Stdin = strings.NewReader("REMOVE\n")
	if out2, err := outCmd.CombinedOutput(); err != nil {
		t.Fatalf("logout.sh omp failed: %v: %s", err, out2)
	}
	if _, err := os.Stat(secretFile); !os.IsNotExist(err) {
		t.Fatalf("secret file should be removed after logout, err=%v", err)
	}
}

func TestOmpRealUsesGatewayAndGLM(t *testing.T) {
	if !realProviders["omp"].UseGateway || realProviders["omp"].Host != "api.z.ai" {
		t.Fatalf("omp must use credential gateway with api.z.ai, got %+v", realProviders["omp"])
	}
	cmd := strings.Join(ompCommandFor(modeSafe, false), " ")
	if !strings.Contains(cmd, "--model zai/glm-") {
		t.Fatalf("real omp must default to GLM on zai, got %s", cmd)
	}
}
