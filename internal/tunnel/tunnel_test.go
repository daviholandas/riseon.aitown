package tunnel

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestDefaultForwardsAndBuildSSHArgs(t *testing.T) {
	cfg := config.ExampleConfig()
	all := DefaultForwards(cfg)
	if len(all) < 6 {
		t.Fatalf("expected Hub + Spoke forwards, got %d", len(all))
	}

	hubOnly, err := FilterForwards(all, "hub")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range hubOnly {
		if f.Target != sshx.TargetHub {
			t.Fatalf("expected only hub forwards, got %+v", f)
		}
	}

	client := sshx.NewClient(cfg)
	hubArgs, err := BuildSSHArgs(client, sshx.TargetHub, hubOnly)
	if err != nil {
		t.Fatalf("BuildSSHArgs hub failed: %v", err)
	}
	if !slices.Contains(hubArgs, "-N") || !slices.Contains(hubArgs, "ExitOnForwardFailure=yes") {
		t.Fatalf("missing -N or ExitOnForwardFailure in hub args: %v", hubArgs)
	}
	hubJoined := strings.Join(hubArgs, " ")
	if !strings.Contains(hubJoined, "127.0.0.1:9120:127.0.0.1:9120") || !strings.Contains(hubJoined, "StrictHostKeyChecking=yes") {
		t.Fatalf("unexpected Hub SSH forward flags: %s", hubJoined)
	}

	spokeArgs, err := BuildSSHArgs(client, sshx.TargetSpoke, all)
	if err != nil {
		t.Fatalf("BuildSSHArgs spoke failed: %v", err)
	}
	if !slices.Contains(spokeArgs, "-T") || slices.Contains(spokeArgs, "-N") || !slices.Contains(spokeArgs, "ExitOnForwardFailure=yes") {
		t.Fatalf("expected -T (not -N) and ExitOnForwardFailure in spoke args: %v", spokeArgs)
	}
	spokeJoined := strings.Join(spokeArgs, " ")
	if !strings.Contains(spokeJoined, "127.0.0.1:3000:127.0.0.1:13000") ||
		!strings.Contains(spokeJoined, "127.0.0.1:8080:127.0.0.1:18080") ||
		!strings.Contains(spokeJoined, "127.0.0.1:8000:127.0.0.1:18000") ||
		!strings.Contains(spokeJoined, "127.0.0.1:3001:127.0.0.1:13001") {
		t.Fatalf("unexpected Spoke SSH forward flags: %s", spokeJoined)
	}
	if !strings.Contains(spokeJoined, "sudo -n bash -c") || !strings.Contains(spokeJoined, "svc/victoria-metrics-grafana") {
		t.Fatalf("expected Spoke port-forward supervisor script in args: %s", spokeJoined)
	}
}

func TestResolveHubForwards(t *testing.T) {
	cfg := config.ExampleConfig()
	all := DefaultForwards(cfg)

	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		if !strings.Contains(cmd, "aitown-hermes") || !strings.Contains(cmd, "aitown-komodo-core") || !strings.Contains(cmd, "aitown-hub_internal-net") {
			t.Fatalf("unexpected docker inspect command: %s", cmd)
		}
		return "/aitown-hermes=172.24.0.7\n/aitown-komodo-core=172.24.0.5\n", "", nil
	}

	resolved, err := ResolveHubForwards(context.Background(), client, all)
	if err != nil {
		t.Fatalf("ResolveHubForwards failed: %v", err)
	}
	ips := map[string]string{}
	for _, f := range resolved {
		if f.Target == sshx.TargetHub {
			ips[f.Name] = f.RemoteHost
		}
	}
	if ips["hermes-dashboard"] != "172.24.0.7" || ips["komodo"] != "172.24.0.5" {
		t.Fatalf("unexpected resolved Hub IPs: %+v", ips)
	}

	hubArgs, err := BuildSSHArgs(client, sshx.TargetHub, resolved)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(hubArgs, " ")
	if !strings.Contains(joined, "127.0.0.1:9119:172.24.0.7:9119") || !strings.Contains(joined, "127.0.0.1:9120:172.24.0.5:9120") {
		t.Fatalf("expected resolved container IPs in SSH flags: %s", joined)
	}

	t.Run("rejects invalid or missing IP fail-closed", func(t *testing.T) {
		badClient := sshx.NewClient(cfg)
		badClient.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
			return "/aitown-hermes=not-an-ip\n/aitown-komodo-core=172.24.0.5\n", "", nil
		}
		if _, err := ResolveHubForwards(context.Background(), badClient, all); err == nil {
			t.Fatal("expected invalid IP error")
		}

		missingClient := sshx.NewClient(cfg)
		missingClient.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
			return "/aitown-hermes=172.24.0.7\n", "", nil
		}
		if _, err := ResolveHubForwards(context.Background(), missingClient, all); err == nil {
			t.Fatal("expected missing container IP error")
		}
	})
}

func TestBuildSpokePortForwardScriptValidation(t *testing.T) {
	cfg := config.ExampleConfig()
	script, err := BuildSpokePortForwardScript(DefaultForwards(cfg))
	if err != nil {
		t.Fatalf("BuildSpokePortForwardScript failed: %v", err)
	}
	for _, want := range []string{
		"trap cleanup EXIT INT TERM HUP",
		"cat >/dev/null",
		"run_pf argocd svc/argocd-server 18080 80",
		"run_pf forge svc/forgejo-http 13000 3000",
		"run_pf ci svc/woodpecker-server 18000 80",
		"run_pf monitoring svc/victoria-metrics-grafana 13001 80",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected %q in script:\n%s", want, script)
		}
	}

	if _, err := BuildSpokePortForwardScript([]Forward{
		{Name: "a", K8sNamespace: "argocd", K8sResource: "svc/argocd-server", RemotePort: 18080, K8sPort: 80},
		{Name: "b", K8sNamespace: "ci", K8sResource: "svc/woodpecker-server", RemotePort: 18080, K8sPort: 80},
	}); err == nil {
		t.Fatal("expected duplicate spoke relay port error")
	}

	for name, bad := range map[string]Forward{
		"bad namespace":  {Name: "x", K8sNamespace: "argocd;rm", K8sResource: "svc/argocd-server", RemotePort: 18080, K8sPort: 80},
		"bad resource":   {Name: "x", K8sNamespace: "argocd", K8sResource: "pod/foo", RemotePort: 18080, K8sPort: 80},
		"shell inject":   {Name: "x", K8sNamespace: "argocd", K8sResource: "svc/foo$(id)", RemotePort: 18080, K8sPort: 80},
		"zero port":      {Name: "x", K8sNamespace: "argocd", K8sResource: "svc/argocd-server", RemotePort: 0, K8sPort: 80},
		"bad k8s port":   {Name: "x", K8sNamespace: "argocd", K8sResource: "svc/argocd-server", RemotePort: 18080, K8sPort: 70000},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildSpokePortForwardScript([]Forward{bad}); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
}
