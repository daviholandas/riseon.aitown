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
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		switch {
		case strings.Contains(cmd, "get ns products"):
			return "false", "", nil
		case strings.Contains(cmd, "-n ci get networkpolicy"):
			return "true", "private-error", errors.New("failed")
		case strings.Contains(cmd, "docker ps"):
			return "idle", "", nil
		case strings.Contains(cmd, "docker info"):
			return "true\nprivate-output", "", nil
		default:
			return "true", "", nil
		}
	}
	rep := AuditRuntime(context.Background(), client)
	if rep.Status != "failed" || rep.Failed != 3 || rep.Warnings != 1 || strings.Contains(fmt.Sprint(rep), "private-") {
		t.Fatalf("expected sanitized failures for missing namespace, policy, malformed output and idle worker warning: %+v", rep)
	}
	rep = AuditRuntime(context.Background(), nil)
	if rep.Failed != rep.ChecksTotal || rep.ChecksTotal == 0 {
		t.Fatal("missing SSH client passed")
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
