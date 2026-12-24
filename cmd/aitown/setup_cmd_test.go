package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/provision"
)

func TestSetupHubImagesSyncCommand(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"setup", "hub-images-sync"})
	if err != nil || cmd != hubImagesSyncCmd {
		t.Fatalf("command not wired: %v %v", cmd, err)
	}
	for _, f := range []string{"rev", "images-env", "hub-env", "check-only"} {
		if cmd.Flags().Lookup(f) == nil {
			t.Errorf("missing --%s", f)
		}
	}

	dir := t.TempDir()
	hubEnv := filepath.Join(dir, ".env")
	body := "AITOWN_REPOSITORY=example-owner/example-repo\nAITOWN_IMAGE_PREFIX=ghcr.io/example-owner\n"
	if err := os.WriteFile(hubEnv, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(registryTokenEnv, "registry-secret")
	rev := strings.Repeat("a", 40)
	var got provision.HubImagesSyncOptions
	orig, origJSON := syncHubImages, flagJSON
	t.Cleanup(func() {
		syncHubImages, flagJSON = orig, origJSON
		hubImagesCheckOnly = false
		rootCmd.SetArgs(nil)
	})
	syncHubImages = func(_ context.Context, o provision.HubImagesSyncOptions) (provision.HubImagesSyncReport, error) {
		got = o
		return provision.HubImagesSyncReport{Status: provision.HubImagesStatusVerified, Revision: o.TargetRev, Path: o.ImagesEnvPath}, nil
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	rootCmd.SetArgs([]string{"setup", "hub-images-sync", "--rev", rev, "--hub-env", hubEnv,
		"--images-env", filepath.Join(dir, "hub-images.env"), "--check-only", "--json"})
	runErr := rootCmd.Execute()
	os.Stdout = stdout
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if runErr != nil {
		t.Fatal(runErr)
	}
	var report provision.HubImagesSyncReport
	if err := json.Unmarshal(out, &report); err != nil || report.Status != "verified" {
		t.Fatalf("unexpected output %q: %v", out, err)
	}
	if strings.Contains(string(out), "registry-secret") {
		t.Fatal("registry token printed")
	}
	if got.Repository != "example-owner/example-repo" || got.ImagePrefix != "ghcr.io/example-owner" || got.TargetRev != rev ||
		!got.CheckOnly || got.RegistryToken != "registry-secret" || got.ImagesEnvPath != filepath.Join(dir, "hub-images.env") {
		t.Fatalf("unexpected options %+v", got)
	}
	if after, _ := os.ReadFile(hubEnv); string(after) != body {
		t.Fatal("--hub-env was modified")
	}
}
