package security

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestRuntimeEvidence(t *testing.T) {
	cfg := config.ExampleConfig()
	client := sshx.NewClient(cfg)
	var calls int
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		calls++
		if stdin == nil || args[len(args)-1] != "bash -s" {
			t.Fatalf("expected batched bash -s invocation with stdin, got args=%v stdin=%v", args, stdin != nil)
		}
		rawScript, err := io.ReadAll(stdin)
		if err != nil {
			t.Fatal(err)
		}
		script := string(rawScript)
		target := args[len(args)-3]
		switch {
		case strings.Contains(target, cfg.Hub.EffectiveHost()):
			if !strings.Contains(script, "docker ps") || !strings.Contains(script, "docker info") {
				t.Fatalf("hub batch script missing expected probes: %s", script)
			}
			return strings.Join([]string{
				"nftables=true",
				"gvisor=true private-output",
				"docker-user=true",
				"networks=true",
				"hermes-isolation=true",
				"gateway=true",
				"broker=true",
				"workers=idle",
			}, "\n") + "\n", "", nil
		case strings.Contains(target, cfg.Spoke.EffectiveHost()):
			if !strings.Contains(script, "get ns products") || !strings.Contains(script, "-n ci get networkpolicy") {
				t.Fatalf("spoke batch script missing expected probes: %s", script)
			}
			// Include: explicit false (psa-products), missing line (netpol-ci), and duplicate spoof attempt (psa-forge).
			return strings.Join([]string{
				"nftables=true",
				"internal-gateway=true",
				"public-gateway=true",
				"psa-ci=true",
				"psa-forge=true",
				"psa-forge=false",
				"psa-kyverno=true",
				"psa-renovate=true",
				"psa-products=false",
				"netpol-argocd=true",
				"netpol-cert-manager=true",
				"netpol-ci-build=true",
				"netpol-forge=true",
				"netpol-gateway-system=true",
				"netpol-kyverno=true",
				"netpol-monitoring=true",
				"netpol-products=true",
				"netpol-renovate=true",
			}, "\n") + "\n", "", nil
		default:
			return "", "", fmt.Errorf("unexpected target %s", target)
		}
	}
	rep := AuditRuntime(context.Background(), client)
	if calls != 2 {
		t.Fatalf("expected 2 batched SSH calls (hub + spoke), got %d", calls)
	}
	// 5 failures: gvisor (extra output), housekeeper (missing), psa-forge (duplicate), psa-products (false), netpol-ci (missing).
	if rep.Status != "failed" || rep.Failed != 5 || rep.Warnings != 1 || strings.Contains(fmt.Sprint(rep), "private-") {
		t.Fatalf("expected sanitized failures and idle worker warning: %+v", rep)
	}

	// An SSH failure with private stderr must fail all target probes without leaking stderr.
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		if strings.Contains(args[len(args)-3], cfg.Spoke.EffectiveHost()) {
			return "nftables=true\n", "private-error", errors.New("failed")
		}
		return strings.Join([]string{
			"nftables=true", "gvisor=true", "docker-user=true", "networks=true",
			"hermes-isolation=true", "gateway=true", "broker=true", "workers=true", "housekeeper=true",
		}, "\n") + "\n", "", nil
	}
	rep = AuditRuntime(context.Background(), client)
	if rep.Status != "failed" || rep.Failed != 18 || strings.Contains(fmt.Sprint(rep), "private-") {
		t.Fatalf("expected all 18 spoke probes to fail silently on SSH error: %+v", rep)
	}

	rep = AuditRuntime(context.Background(), nil)
	if rep.Failed != rep.ChecksTotal || rep.ChecksTotal == 0 {
		t.Fatal("missing SSH client passed")
	}
}

func TestBatchedRuntimeScriptWorkersIdleVsPass(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq unavailable")
	}
	idleBody := `ids=$(true) || exit 1
if [ -z "$ids" ]; then echo idle; exit 0; fi
echo '[{"ok":true}]' | jq -e 'length == 1'`
	passBody := `echo '{"ok":true}' | jq -e '.ok == true'`
	failBody := `echo '{"ok":false}' | jq -e '.ok == true'`
	script := buildRuntimeProbeScript([]runtimeProbe{
		{id: "workers", body: idleBody},
		{id: "other", body: passBody},
		{id: "broken", body: failBody},
	})
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("batched probe script failed: %v (%s)", err, out)
	}
	got := parseRuntimeProbeOutput(string(out))
	if got["workers"] != "idle" || got["other"] != "true" || got["broken"] != "false" {
		t.Fatalf("unexpected parsed outputs: %+v (raw=%q)", got, out)
	}
}

// Exercise the exact remote predicates locally with synthetic Docker/Kubernetes
// objects. No live daemon, credentials or cluster are used.
func TestRuntimePredicates(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq unavailable")
	}
	const container = `[{"State":{"Running":true},"HostConfig":{"Mounts":[{"Target":"/workspaces/task","VolumeOptions":{"Subpath":"task"}}],"CapDrop":["ALL"],"Privileged":false,
		"SecurityOpt":["no-new-privileges:true"],"Runtime":"runsc","ReadonlyRootfs":true,"AutoRemove":true,
		"Memory":1073741824,"NanoCpus":1000000000,"PidsLimit":512},
		"Mounts":[{"Name":"aitown-hub_hermes-workspaces","Type":"volume","Source":"/var/lib/docker/volumes/data","Destination":"/workspaces/task"}],
		"Config":{"Env":["HTTPS_PROXY=http://aitown-sandbox-egress-proxy:3128"],
		"User":"1000:1000","Labels":{"aitown.io/task-id":"task"}},
		"NetworkSettings":{"Networks":{"aitown-sandbox-net":{}}}}]`
	hermes := strings.Replace(container, `"aitown-sandbox-net":{}`, `"aitown-hermes-net":{},"aitown-hub_internal-net":{}`, 1)
	hermes = strings.Replace(hermes, `"HTTPS_PROXY=http://aitown-sandbox-egress-proxy:3128"`, `"HTTPS_PROXY=http://aitown-hermes-egress-proxy:3128","OPENAI_API_KEY=aitown-credential-gateway"`, 1)
	const gateway = `{"metadata":{"name":"public-gateway"},"spec":{"listeners":[{"protocol":"HTTPS","port":443,"tls":{"mode":"Terminate"},"allowedRoutes":{"namespaces":{"from":"Selector","selector":{"matchLabels":{"aitown.io/public-ingress":"allowed"}}}}}]}}`
	const policy = `{"metadata":{"name":"default-deny-all"},"spec":{"podSelector":{},"policyTypes":["Ingress","Egress"]}}`
	const fwValid = `{"nftables":[{"chain":{"family":"inet","table":"aitown_filter","name":"input","type":"filter","hook":"input","policy":"drop"}}]}`
	const brokerValid = `[{"State":{"Running":true},"HostConfig":{"Privileged":false,"CapAdd":[],"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"none","ReadonlyRootfs":true},"Mounts":[{"Source":"/var/run/sandbox-broker","Destination":"/run/sandbox-broker"}],"Config":{"User":"1000:1000","Env":["BROKER_RUNTIME=runsc","BROKER_MAX_CONCURRENT=3","BROKER_SANDBOX_NETWORK=aitown-sandbox-net","BROKER_EGRESS_PROXY_URL=http://aitown-sandbox-egress-proxy:3128"]}}]`
	for _, tc := range []struct {
		name, filter, input string
		pass                bool
	}{
		{"firewall drop", firewallPolicy, fwValid, true},
		{"firewall accept", firewallPolicy, strings.Replace(fwValid, `"policy":"drop"`, `"policy":"accept"`, 1), false},
		{"firewall wrong table", firewallPolicy, strings.Replace(fwValid, `"aitown_filter"`, `"other"`, 1), false},
		{"broker valid", brokerGuard, brokerValid, true},
		{"broker bridge net", brokerGuard, strings.Replace(brokerValid, `"NetworkMode":"none"`, `"NetworkMode":"bridge"`, 1), false},
		{"broker root", brokerGuard, strings.Replace(brokerValid, `"1000:1000"`, `"0:0"`, 1), false},
		{"broker wrong runtime", brokerGuard, strings.Replace(brokerValid, `"BROKER_RUNTIME=runsc"`, `"BROKER_RUNTIME=runc"`, 1), false},
		{"gateway", gatewayListeners, gateway, true},
		{"no opt-in", gatewayListeners, strings.Replace(gateway, "Selector", "All", 1), false},
		{"http", gatewayListeners, strings.Replace(gateway, "443", "80", 1), false},
		{"worker", workerGuard, container, true},
		{"worker with per-task cache mount", workerGuard,
			strings.Replace(
				strings.Replace(container, `{"Target":"/workspaces/task","VolumeOptions":{"Subpath":"task"}}`, `{"Target":"/workspaces/task","VolumeOptions":{"Subpath":"task"}},{"Target":"/cache","VolumeOptions":{"Subpath":"task/.aitown-cache"}}`, 1),
				`"Destination":"/workspaces/task"}`,
				`"Destination":"/workspaces/task"},{"Name":"aitown-hub_hermes-workspaces","Type":"volume","Source":"fixture","Destination":"/cache"}`,
				1,
			), true},
		{"worker with cross-task cache subpath", workerGuard,
			strings.Replace(
				strings.Replace(container, `{"Target":"/workspaces/task","VolumeOptions":{"Subpath":"task"}}`, `{"Target":"/workspaces/task","VolumeOptions":{"Subpath":"task"}},{"Target":"/cache","VolumeOptions":{"Subpath":"other/.aitown-cache"}}`, 1),
				`"Destination":"/workspaces/task"}`,
				`"Destination":"/workspaces/task"},{"Name":"aitown-hub_hermes-workspaces","Type":"volume","Source":"fixture","Destination":"/cache"}`,
				1,
			), false},
		{"worker credential", workerGuard, strings.Replace(container, `"Env":[`, `"Env":["GEMINI_API_KEY=dummy",`, 1), false},
		{"worker github token", workerGuard, strings.Replace(container, `"Env":[`, `"Env":["GITHUB_TOKEN=dummy",`, 1), false},
		{"worker restic password", workerGuard, strings.Replace(container, `"Env":[`, `"Env":["RESTIC_PASSWORD=dummy",`, 1), false},
		{"worker aws key", workerGuard, strings.Replace(container, `"Env":[`, `"Env":["AWS_SECRET_ACCESS_KEY=dummy",`, 1), false},
		{"worker sops key", workerGuard, strings.Replace(container, `"Env":[`, `"Env":["SOPS_AGE_KEY_FILE=/tmp/k",`, 1), false},
		{"incorrect subpath", workerGuard, strings.Replace(container, `"Subpath":"task"`, `"Subpath":"other"`, 1), false},
		{"wrong runtime", workerGuard, strings.Replace(container, "runsc", "runc", 1), false},
		{"bad mount", workerGuard, strings.Replace(container, "/workspaces/task", "/workspaces/other", 1), false},
		{"unlimited pids", workerGuard, strings.Replace(container, "512", "0", 1), false},
		{"hermes", hermesGuard, hermes, true},
		{"provider token", hermesGuard, strings.Replace(hermes, "OPENAI_API_KEY=aitown-credential-gateway", "OPENAI_API_KEY=dummy", 1), false},
		{"docker socket", hermesGuard, strings.Replace(hermes, "/var/lib/docker/volumes/data", "/var/run/docker.sock", 1), false},
		{"extra network", hermesGuard, strings.Replace(hermes, `"aitown-hermes-net"`, `"edge-net":{},"aitown-hermes-net"`, 1), false},
		{"default deny", defaultDeny, policy, true},
		{"egress exception", defaultDeny, strings.Replace(policy, `"podSelector"`, `"egress":[{}],"podSelector"`, 1), false},
		{"partial deny", defaultDeny, strings.Replace(policy, `,"Egress"`, "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", runtimePredicate("cat", tc.filter))
			cmd.Stdin = strings.NewReader(tc.input)
			out, err := cmd.CombinedOutput()
			if got := strings.TrimSpace(string(out)); (tc.pass && (got != "true" || err != nil)) || (!tc.pass && (got != "false" || err == nil)) {
				t.Fatalf("unexpected predicate result %q (%v)", out, err)
			}
		})
	}
}
