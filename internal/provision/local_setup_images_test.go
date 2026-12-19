package provision

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// `aitown setup --role hub` starts the stack with `--pull never`, so `make hub-images-pull` (the only pull it runs) must
// fetch every image hub/compose.yaml references: the signed project images after verification, and the third-party
// ones by their pinned digest.
func TestHubImagesPullFetchesEveryComposeImage(t *testing.T) {
	// The opt-in Factory Housekeeper images are verified and pulled only while its compose profile is enabled.
	t.Run("housekeeper profile disabled", func(t *testing.T) { checkHubImagesPull(t, false) })
	t.Run("housekeeper profile enabled", func(t *testing.T) { checkHubImagesPull(t, true) })
}

func checkHubImagesPull(t *testing.T, housekeeper bool) {
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make not installed")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	env := map[string]string{"AITOWN_IMAGE_PREFIX": "ghcr.io/example-owner", "SANDBOX_BASE_IMAGE": "aitown/sandbox-base:1.0.0"}
	for _, v := range []string{"HERMES", "SANDBOX_BROKER", "SANDBOX_EGRESS_PROXY", "SANDBOX_BASE", "CREDENTIAL_GATEWAY"} {
		env["AITOWN_"+v+"_DIGEST"] = digest
	}
	if housekeeper {
		env["COMPOSE_PROFILES"] = "housekeeper"
		env["AITOWN_HOUSEKEEPER_DIGEST"] = "sha256:" + strings.Repeat("b", 64)
		env["AITOWN_HOUSEKEEPER_HUB_DIGEST"] = "sha256:" + strings.Repeat("c", 64)
	}
	dir := t.TempDir()
	var envFile strings.Builder
	for k, v := range env {
		envFile.WriteString(k + "=" + v + "\n")
	}
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte(envFile.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"docker": `echo "docker $*" >> "$LOG"`,
		"cosign": `echo "cosign $*" >> "$LOG"; exit "$COSIGN_EXIT"`,
		"gh":     `exit 1`, // not logged in: the GitHub attestation API is not consulted
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(cosignExit string) ([]string, error) {
		t.Helper()
		logPath := filepath.Join(t.TempDir(), "calls.log")
		cmd := exec.Command(makeBin, "-C", repoRoot, "--no-print-directory", "hub-images-pull",
			"AITOWN_REPOSITORY=example-owner/example-repo", "AITOWN_ENV_FILE="+envPath)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "LOG=" + logPath, "COSIGN_EXIT=" + cosignExit}
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Logf("make output:\n%s", out)
		}
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(raw)), "\n"), runErr
	}

	calls, err := run("0")
	if err != nil {
		t.Fatalf("hub-images-pull failed: %v", err)
	}
	pulled := map[string]bool{}
	lastVerify, firstPull := -1, -1
	for i, c := range calls {
		if strings.HasPrefix(c, "cosign ") {
			lastVerify = i
		}
		if ref, ok := strings.CutPrefix(c, "docker pull "); ok {
			pulled[ref] = true
			if firstPull < 0 {
				firstPull = i
			}
		}
	}
	if lastVerify < 0 || firstPull < lastVerify {
		t.Fatalf("every signature must be verified before the first pull:\n%s", strings.Join(calls, "\n"))
	}

	raw, err := os.ReadFile(filepath.Join(repoRoot, "hub", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var compose struct {
		Services map[string]struct {
			Image    string
			Profiles []string
		}
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatal(err)
	}
	variable := regexp.MustCompile(`\$\{([A-Z0-9_]+)[^}]*\}`)
	wanted := map[string]bool{}
	for name, svc := range compose.Services {
		if !housekeeper && slices.Contains(svc.Profiles, "housekeeper") {
			continue // never started, so its (placeholder) image must not be pulled
		}
		ref := variable.ReplaceAllStringFunc(svc.Image, func(m string) string { return env[variable.FindStringSubmatch(m)[1]] })
		wanted[ref] = true
		if !strings.Contains(ref, "@sha256:") {
			t.Errorf("service %s image %q is not pinned by digest", name, ref)
		}
		if !pulled[ref] {
			t.Errorf("service %s: %s is never pulled, so `up --pull never` cannot start it", name, ref)
		}
	}
	for ref := range pulled {
		if !wanted[ref] {
			t.Errorf("pulled %s, which no Hub service uses", ref)
		}
	}

	// A failed signature check still stops everything, third-party images included.
	calls, err = run("1")
	if err == nil {
		t.Fatal("expected a verification failure to fail hub-images-pull")
	}
	for _, c := range calls {
		if strings.HasPrefix(c, "docker ") {
			t.Fatalf("docker ran after a failed verification: %v", calls)
		}
	}
}
