package readiness

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestDoctorSmokeAndFormatTable(t *testing.T) {
	cfg := config.ExampleConfig()
	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "true\n", "", nil
	}

	rep := Smoke(context.Background(), client, "all")
	if !rep.Healthy || len(rep.Probes) < 10 {
		t.Fatalf("expected healthy smoke report, got %+v", rep)
	}
	tbl := FormatTable(rep)
	if !strings.Contains(tbl, "HEALTHY") || !strings.Contains(tbl, "sandbox-broker-sock") {
		t.Fatalf("unexpected formatted status table:\n%s", tbl)
	}

	// Simulate failure on critical probe.
	client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "", "connection refused", errors.New("exit 255")
	}
	bad := Doctor(context.Background(), client, "hub")
	if bad.Healthy {
		t.Fatal("expected unhealthy report on SSH error")
	}
	if strings.Contains(FormatTable(bad), "connection refused") {
		t.Fatal("remote error was disclosed")
	}
	if !strings.Contains(FormatTable(bad), "DEGRADED") {
		t.Fatal("expected DEGRADED banner")
	}
}

func TestReadinessMissingEvidence(t *testing.T) {
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "NotReady\nRunning\nprivate-data", "", nil
	}
	for _, target := range []string{"all", "hub", "spoke", "invalid"} {
		rep := Smoke(context.Background(), client, target)
		if rep.Healthy || strings.Contains(FormatTable(rep), "private-data") {
			t.Fatalf("unverified %s probe passed or leaked raw output", target)
		}
	}
}

func TestReadinessPredicates(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq unavailable")
	}
	const nodes = `{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	const pod = `{"items":[{"metadata":{"ownerReferences":[{"kind":"ReplicaSet"}]},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"ready":true}]}}]}`
	var apps []string
	for _, name := range strings.Fields("aitown-spoke-root admission-policy cert-manager envoy-gateway forgejo kyverno platform-config platform-gateway-policy platform-policies renovate victoria-metrics woodpecker woodpecker-build") {
		apps = append(apps, `{"metadata":{"name":"`+name+`"},"status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"}}}`)
	}
	allApps := `{"items":[` + strings.Join(apps, ",") + `]}`
	for _, tc := range []struct {
		name, filter, input string
		pass                bool
	}{
		{"ready node", nodesReady, nodes, true},
		{"not ready node", nodesReady, strings.Replace(nodes, "True", "False", 1), false},
		{"ready pod", podsReady, pod, true},
		{"running unready pod", podsReady, strings.Replace(pod, "true", "false", 1), false},
		{"missing pods", podsReady, `{"items":[]}`, false},
		{"apps", argoReady, allApps, true},
		{"missing mandatory app", argoReady, strings.Replace(allApps, "woodpecker-build", "other", 1), false},
		{"degraded app", argoReady, strings.Replace(allApps, "Healthy", "Degraded", 1), false},
		{"stale app", argoReady, strings.Replace(allApps, "Synced", "OutOfSync", 1), false},
		{"healthy broker", brokerReady, `{"ok":true,"runtime":"runsc","max_concurrent":3}`, true},
		{"incorrect runtime", brokerReady, `{"ok":true,"runtime":"runc","max_concurrent":3}`, false},
		{"excess workers", brokerReady, `{"ok":true,"runtime":"runsc","max_concurrent":4}`, false},
		{"offline tailnet", tailnetReady, `{"BackendState":"Running","Self":{"Online":false},"TailscaleIPs":["fixture"]}`, false},
		{"profile routes ready", profileRoutesReady, `{"ok":true,"profiles":[{"name":"architect-lead","ok":true},{"name":"engineer","ok":true},{"name":"reviewer","ok":true}]}`, true},
		{"profile routes top-level false", profileRoutesReady, `{"ok":false,"profiles":[{"name":"architect-lead","ok":true},{"name":"engineer","ok":true},{"name":"reviewer","ok":true}]}`, false},
		{"profile route failing", profileRoutesReady, `{"ok":true,"profiles":[{"name":"architect-lead","ok":true},{"name":"engineer","ok":true},{"name":"reviewer","ok":false}]}`, false},
		{"profile routes missing profile", profileRoutesReady, `{"ok":true,"profiles":[{"name":"architect-lead","ok":true},{"name":"engineer","ok":true}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", checkJSON("cat", tc.filter))
			cmd.Stdin = strings.NewReader(tc.input)
			out, err := cmd.CombinedOutput()
			if got := strings.TrimSpace(string(out)); (tc.pass && (got != "true" || err != nil)) || (!tc.pass && (got != "false" || err == nil)) {
				t.Fatalf("unexpected result %q (%v)", out, err)
			}
		})
	}
}
