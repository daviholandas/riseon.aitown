package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// config.yaml is a single-file bind mount replaced by rename and headscale reads dns.extra_records only at startup, so
// a running container keeps the config it was created with until it is recreated: `compose up` alone does not, because
// the service definition did not change. The fake runner below behaves that way.
func TestApplySetupBrightRecreatesHeadscaleOnlyWhenRenderedConfigChanges(t *testing.T) {
	repoDir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ansible/bright.yml", "- hosts: localhost\n")
	write("nodes/bright/headscale/config.yaml.tmpl", "bright: ${BRIGHT_TAILNET_IP}\nforge: ${HANDOVER_TAILNET_IP}\n")
	plan, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}

	loaded, created := "", 0 // what the headscale container read at startup, and how often it was (re)created
	failUp := false
	runLocal := func(_ context.Context, _ string, name string, args ...string) error {
		up := slices.Index(args, "up")
		if name != "docker" || up < 0 {
			return nil
		}
		if failUp {
			return errors.New("docker daemon unavailable")
		}
		var services []string
		for i := up + 1; i < len(args); i++ {
			switch {
			case args[i] == "--pull":
				i++
			case args[i][0] != '-':
				services = append(services, args[i])
			}
		}
		force := slices.Contains(args, "--force-recreate")
		if force && !slices.Equal(services, []string{"headscale"}) {
			t.Fatalf("only headscale may be force-recreated: %v", args)
		}
		if len(services) > 0 && !slices.Contains(services, "headscale") {
			return nil
		}
		if created == 0 || force {
			raw, err := os.ReadFile(filepath.Join(repoDir, "nodes", "bright", "headscale", "config.yaml"))
			if err != nil {
				return err
			}
			loaded, created = string(raw), created+1
		}
		return nil
	}
	// apply replaces nodes/bright/.env like `aitown secrets apply` does, then runs setup.
	apply := func(brightIP, handoverIP string, onHost bool) error {
		t.Helper()
		write("nodes/bright/.env", "AITOWN_REPOSITORY=example-owner/example-repo\nBRIGHT_TAILNET_IP="+brightIP+"\nHANDOVER_TAILNET_IP="+handoverIP+"\n")
		_, err := ApplySetup(context.Background(), SetupOptions{
			Role:            "bright",
			RepoDir:         repoDir,
			ApprovePlan:     plan.Hash,
			LookupDockerGID: func() (string, error) { return "989", nil },
			HostHasIP:       func(string) bool { return onHost },
			RunLocal:        runLocal,
		})
		return err
	}
	check := func(step, want string, wantCreated int) {
		t.Helper()
		if loaded != want || created != wantCreated {
			t.Fatalf("%s: headscale runs with %q after %d creations, want %q after %d", step, loaded, created, want, wantCreated)
		}
	}

	if err := apply("100.64.0.10", "100.64.0.20", false); err != nil {
		t.Fatal(err)
	}
	check("first boot, placeholder addresses", "bright: 100.64.0.10\nforge: 100.64.0.20\n", 1)

	if err := apply("100.64.0.1", "100.64.0.2", true); err != nil {
		t.Fatal(err)
	}
	check("after the nodes joined", "bright: 100.64.0.1\nforge: 100.64.0.2\n", 2)

	if err := apply("100.64.0.1", "100.64.0.2", true); err != nil {
		t.Fatal(err)
	}
	check("unchanged config", "bright: 100.64.0.1\nforge: 100.64.0.2\n", 2)

	// A run that rendered the new config but failed before headscale was recreated is completed by the next one.
	failUp = true
	if err := apply("100.64.0.1", "100.64.0.3", true); err == nil {
		t.Fatal("expected the compose failure to propagate")
	}
	failUp = false
	if err := apply("100.64.0.1", "100.64.0.3", true); err != nil {
		t.Fatal(err)
	}
	check("retry after a failed up", "bright: 100.64.0.1\nforge: 100.64.0.3\n", 3)

	// Same for the headscale-only path while the Bright is not on the tailnet.
	if err := apply("100.64.0.9", "100.64.0.3", false); err != nil {
		t.Fatal(err)
	}
	check("awaiting tailnet, changed config", "bright: 100.64.0.9\nforge: 100.64.0.3\n", 4)
}
