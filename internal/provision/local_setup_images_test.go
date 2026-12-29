package provision

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// `aitown setup --role bright` starts the stack with `--pull never`, so `make bright-images-pull` (the only pull it runs) must
// fetch every image nodes/bright/compose.yaml references: the signed project images after verification, and the third-party
// ones by their pinned digest.
func TestBrightImagesPullFetchesEveryComposeImage(t *testing.T) {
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
		cmd := exec.Command(makeBin, "-C", repoRoot, "--no-print-directory", "bright-images-pull",
			"AITOWN_REPOSITORY=example-owner/example-repo", "AITOWN_ENV_FILE="+envPath,
			"AITOWN_IMAGES_ENV_FILE="+filepath.Join(dir, "absent.env"))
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
		t.Fatalf("bright-images-pull failed: %v", err)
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

	raw, err := os.ReadFile(filepath.Join(repoRoot, "nodes", "bright", "compose.yaml"))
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
			t.Errorf("pulled %s, which no Bright service uses", ref)
		}
	}

	// A failed signature check still stops everything, third-party images included.
	calls, err = run("1")
	if err == nil {
		t.Fatal("expected a verification failure to fail bright-images-pull")
	}
	for _, c := range calls {
		if strings.HasPrefix(c, "docker ") {
			t.Fatalf("docker ran after a failed verification: %v", calls)
		}
	}
}

// Digests in AITOWN_IMAGES_ENV_FILE override the stale ones left in nodes/bright/.env; variables it lacks fall back to nodes/bright/.env.
func TestBrightImagesPullPrefersImagesEnvFile(t *testing.T) {
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make not installed")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	stale, fresh := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	envFile, images := "AITOWN_IMAGE_PREFIX=ghcr.io/example-owner\nSANDBOX_BASE_IMAGE=aitown/sandbox-base:1.0.0\n", ""
	for _, image := range brightImageNames {
		envFile += BrightImageDigestVar(image) + "=" + stale + "\n"
		if image != "hermes" {
			images += BrightImageDigestVar(image) + "=" + fresh + "\n"
		}
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	for name, f := range map[string]struct {
		body string
		mode os.FileMode
	}{
		".env":              {envFile, 0o600},
		"bright-images.env": {images, 0o644},
		"docker":            {"#!/bin/sh\necho \"docker $*\" >> \"$LOG\"\n", 0o700},
		"cosign":            {"#!/bin/sh\nexit 0\n", 0o700},
		"gh":                {"#!/bin/sh\nexit 1\n", 0o700},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(f.body), f.mode); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(makeBin, "-C", repoRoot, "--no-print-directory", "bright-images-pull",
		"AITOWN_REPOSITORY=example-owner/example-repo", "AITOWN_ENV_FILE="+filepath.Join(dir, ".env"))
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "LOG=" + logPath,
		"AITOWN_IMAGES_ENV_FILE=" + filepath.Join(dir, "bright-images.env")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bright-images-pull: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	for _, image := range brightImageNames {
		want := fresh
		if image == "hermes" {
			want = stale
		}
		if !strings.Contains(log, "docker pull ghcr.io/example-owner/aitown-"+image+"@"+want+"\n") {
			t.Errorf("%s not pulled at %s:\n%s", image, want, log)
		}
	}
	if !strings.Contains(log, "docker tag ghcr.io/example-owner/aitown-sandbox-base@"+fresh+" ") {
		t.Errorf("sandbox base tagged from the wrong digest:\n%s", log)
	}
}

func TestApplySetupBrightSyncsToolchainsOnlyWhenStale(t *testing.T) {
	repoDir, stateDir := t.TempDir(), t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in := func(rel string) string { return filepath.Join(repoDir, rel) }
	write(in("ansible/bright.yml"), "- hosts: localhost\n")
	write(in("nodes/bright/.env"), "AITOWN_REPOSITORY=example-owner/example-repo\nBRIGHT_TAILNET_IP=100.64.0.1\nAITOWN_SANDBOX_BASE_DIGEST=sha256:old\n")
	write(in("nodes/bright/compose.yaml"), "services:\n  sandbox-toolchains-init:\n    profiles: [init]\n")
	write(in("nodes/bright/sandbox/mise.toml"), "[tools]\ngo = \"1\"\n")
	images := filepath.Join(t.TempDir(), "bright-images.env")
	t.Setenv(BrightImagesEnvVar, images)
	plan, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(stateDir, toolchainsAppliedFile)

	var ran []string
	var failSync bool
	apply := func() (ExecutionReport, error) {
		ran = nil
		return ApplySetup(context.Background(), SetupOptions{
			Role: "bright", RepoDir: repoDir, ApprovePlan: plan.Hash, StateDir: stateDir,
			LookupDockerGID: func() (string, error) { return "989", nil },
			HostHasIP:       func(string) bool { return true },
			RunLocal: func(_ context.Context, _ string, name string, args ...string) error {
				call := name + " " + strings.Join(args, " ")
				ran = append(ran, call)
				if failSync && strings.HasPrefix(call, "make bright-toolchains-sync") {
					return errors.New("sync failed")
				}

				return nil
			},
		})
	}
	find := func(prefix string) string {
		for _, c := range ran {
			if strings.HasPrefix(c, prefix) {
				return c
			}
		}
		return ""
	}

	// A failed sync fails the setup and leaves no marker.
	failSync = true
	if _, err := apply(); err == nil || find("docker exec") != "" {
		t.Fatalf("expected a failed sync to stop setup, err=%v ran=%v", err, ran)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker written after a failed sync: %v", err)
	}

	// Success: compose up uses only nodes/bright/.env (no images file yet), then sync, write the marker.
	failSync = false
	if _, err := apply(); err != nil {
		t.Fatal(err)
	}
	up := find("docker compose")
	if !strings.HasPrefix(up, "docker compose --env-file "+in("nodes/bright/.env")+" -f ") {
		t.Fatalf("unexpected compose call %q", up)
	}
	if !strings.Contains(find("make bright-images-pull"), BrightImagesEnvVar+"="+images) {
		t.Fatalf("images env path not passed to the pull: %v", ran)
	}
	if strings.Contains(find("make bright-toolchains-sync"), BrightImagesEnvVar) {
		t.Fatalf("unexpected calls %v", ran)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}

	// Unchanged inputs: nothing to do.
	if _, err := apply(); err != nil || find("make bright-toolchains-sync") != "" || find("docker exec") != "" {
		t.Fatalf("unexpected resync err=%v ran=%v", err, ran)
	}

	// A new verified digest is layered over nodes/bright/.env and triggers a sync.
	write(images, "AITOWN_SANDBOX_BASE_DIGEST=sha256:new\n")
	report, err := apply()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(find("docker compose"), "--env-file "+in("nodes/bright/.env")+" --env-file "+images+" -f ") ||
		!strings.Contains(find("make bright-toolchains-sync"), BrightImagesEnvVar+"="+images) ||
		!strings.Contains(report.Detail, "sandbox toolchains synced") {
		t.Fatalf("unexpected run %v report=%+v", ran, report)
	}

	// A mise.toml change alone also triggers it.
	write(in("nodes/bright/sandbox/mise.toml"), "[tools]\ngo = \"2\"\n")
	if _, err := apply(); err != nil || find("make bright-toolchains-sync") == "" {
		t.Fatalf("mise.toml change ignored err=%v ran=%v", err, ran)
	}
}
