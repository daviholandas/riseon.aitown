package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The real harness runs a CLI against its own provider.
//
// The container of the CLI mounts only the volume of that CLI, so the login of
// one CLI is never visible to another. It reaches the provider only through
// the egress proxy of the factory, with the allowlist of that provider, and
// no gateway variable is set: the CLI uses the subscription of the owner.
//
// The driver never reads the login and never prints it.

// realHarness is the harness of a real run.
type realHarness struct {
	*harness
	cli           string
	proxyIP       string
	gatewayName   string
	gatewayAddr   string
	gatewayIP     string
	reportedCalls int // sum of CLI-reported calls from finished checks in this run
	// fakeProvider is the self-test of the real mode: the volume of the CLI
	// holds a fake login and the provider is the fake one of the proof. It
	// proves the plumbing without any credential; it says nothing about the
	// real provider.
	fakeProvider bool
}

// newRealHarnessWith starts the harness of a real run. With fakeProvider the
// volume of the CLI holds a fake login and the provider is the fake one: that
// is the self-test of the plumbing, without any credential.
func newRealHarnessWith(ctx context.Context, prefix, cli string, fakeProvider bool) (*realHarness, error) {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return nil, err
	}
	h.fakeProvider = fakeProvider
	rh := &realHarness{harness: h, cli: cli, fakeProvider: fakeProvider}
	if fakeProvider {
		if err := seedFakeVolume(ctx, h, cli); err != nil {
			return nil, err
		}
	}

	// The egress proxy of the factory, with the allowlist of this CLI.
	allowlist, err := findAllowlist(cli)
	if err != nil {
		return nil, err
	}
	proxy := prefix + "-egress"
	// The proxy sits on the internal network, where the CLI reaches it, and
	// on the network with the route to the internet. The CLI container is on
	// the internal network only: it has no route of its own.
	if err := h.d.startService(ctx, proxy, imagePrefix+"-egress-proxy",
		[]string{h.cliNet, h.drvNet},
		[]string{"EGRESS_PROXY_LISTEN=:3128", "EGRESS_ALLOWLIST_PATH=/etc/aitown/egress-allowlist.yaml"},
		[]string{allowlist + ":/etc/aitown/egress-allowlist.yaml:ro"}); err != nil {
		return nil, err
	}
	h.extra = append(h.extra, proxy)

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		out, _, _ := h.d.run(ctx, nil, "inspect", "-f",
			fmt.Sprintf("{{with index .NetworkSettings.Networks %q}}{{.IPAddress}}{{end}}", h.cliNet), proxy)
		if ip := strings.TrimSpace(out); ip != "" {
			rh.proxyIP = ip
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if rh.proxyIP == "" {
		return nil, fmt.Errorf("the egress proxy of %s has no address", cli)
	}
	// The proxy must answer before the run starts.
	ready := false
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + rh.proxyIP + ":3128/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		return nil, fmt.Errorf("the egress proxy of %s did not answer", cli)
	}
	if realProviders[cli].UseGateway {
		if err := rh.startGateway(ctx); err != nil {
			return nil, err
		}
	}
	return rh, nil
}

// ompGatewayEnvFile returns the host path where login.sh omp stores ZAI_API_KEY
// for the credential gateway container.
func ompGatewayEnvFile() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "aitown", "omp-gateway.env"), nil
}

// findProofFile locates a file under proof/agent-clis/<subdir>/<name>.
func findProofFile(envVar, subdir, name string) (string, error) {
	var dirs []string
	if v := os.Getenv(envVar); v != "" {
		dirs = append(dirs, v)
	}
	if wd, err := os.Getwd(); err == nil {
		for d := wd; ; d = filepath.Dir(d) {
			dirs = append(dirs, filepath.Join(d, subdir), filepath.Join(d, "proof", "agent-clis", subdir))
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s not found (looked in %s)", name, strings.Join(dirs, ", "))
}

// findGatewayRoutes locates proof/agent-clis/gateway/omp-routes.yaml.
func findGatewayRoutes() (string, error) {
	return findProofFile("AGENT_CLI_GATEWAY_DIR", "gateway", "omp-routes.yaml")
}

// startGateway launches the repository's real credential gateway container for
// omp, passing ZAI_API_KEY exclusively to the gateway container via --env-file.
func (h *realHarness) startGateway(ctx context.Context) error {
	routes, err := findGatewayRoutes()
	if err != nil {
		return err
	}
	envFile := ""
	tmpEnv := ""
	if h.fakeProvider {
		f, err := os.CreateTemp("", h.prefix+"-gw-env-")
		if err != nil {
			return err
		}
		tmpEnv = f.Name()
		defer os.Remove(tmpEnv)
		if err := os.Chmod(tmpEnv, 0o600); err != nil {
			_ = f.Close()
			return err
		}
		if _, err := f.WriteString("ZAI_API_KEY=fake-local-key\n"); err != nil {
			_ = f.Close()
			return err
		}
		_ = f.Close()
		envFile = tmpEnv
	} else {
		envFile, err = ompGatewayEnvFile()
		if err != nil {
			return err
		}
		if info, err := os.Stat(envFile); err != nil || info.Size() == 0 {
			return fmt.Errorf("omp Z.AI key file missing at %s; run proof/agent-clis/login.sh omp", envFile)
		}
	}
	gwName := h.prefix + "-gateway"
	args := []string{"run", "-d", "--name", gwName,
		"--network", h.cliNet,
		"--env-file", envFile,
		"-e", "CREDENTIAL_GATEWAY_LISTEN=:8080",
		"-e", "CREDENTIAL_GATEWAY_ROUTES=/etc/aitown/credential-gateway/routes.yaml",
		"-v", routes + ":/etc/aitown/credential-gateway/routes.yaml:ro",
		imagePrefix + "-credential-gateway",
	}
	if _, errOut, err := h.d.run(ctx, nil, args...); err != nil {
		return fmt.Errorf("start credential gateway: %v: %s", err, errOut)
	}
	h.extra = append(h.extra, gwName)
	if _, errOut, err := h.d.run(ctx, nil, "network", "connect", h.drvNet, gwName); err != nil {
		return fmt.Errorf("connect credential gateway to uplink: %v: %s", err, errOut)
	}
	h.gatewayName = gwName
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		out, _, _ := h.d.run(ctx, nil, "inspect", "-f",
			fmt.Sprintf("{{with index .NetworkSettings.Networks %q}}{{.IPAddress}}{{end}}", h.drvNet), gwName)
		if ip := strings.TrimSpace(out); ip != "" {
			h.gatewayIP = ip
			h.gatewayAddr = ip + ":8080"
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if h.gatewayAddr == "" {
		return fmt.Errorf("credential gateway has no uplink address")
	}
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + h.gatewayAddr + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("credential gateway did not answer /healthz")
}

// gatewayCheck verifies that the real credential gateway is healthy with the
// zai route enabled and notes what remains untested locally.
func (h *realHarness) gatewayCheck(ctx context.Context) map[string]any {
	info := map[string]any{
		"route":           "zai",
		"upstream":        "https://api.z.ai",
		"healthy":         false,
		"routes":          []string{},
		"key_in_cli_env":  false,
		"selftest_caveat": "",
	}
	if h.gatewayAddr == "" {
		return info
	}
	resp, err := http.Get("http://" + h.gatewayAddr + "/healthz")
	if err == nil {
		defer resp.Body.Close()
		var hz struct {
			OK     bool     `json:"ok"`
			Routes []string `json:"routes"`
		}
		if json.NewDecoder(resp.Body).Decode(&hz) == nil {
			info["healthy"] = hz.OK
			info["routes"] = hz.Routes
		}
	}
	if h.fakeProvider {
		info["selftest_caveat"] = "credential-gateway blocks private/loopback upstream IPs by SSRF policy, so end-to-end TLS forwarding to https://api.z.ai is untested against the in-Docker fake provider"
	}
	return info
}

// startRealCLI starts the container of a CLI in a real run: it mounts only the
// volume of that CLI (omp has no login volume and uses the credential gateway)
// and it reaches the provider through the proxy.
func (h *realHarness) startRealCLI(ctx context.Context, def cliDef) (*container, error) {
	name := fmt.Sprintf("%s-%s-real", h.prefix, def.Name)
	useGW := realProviders[def.Name].UseGateway
	proxy := "http://" + h.proxyIP + ":3128"
	noProxy := h.srvName
	if h.gatewayName != "" {
		noProxy = noProxy + "," + h.gatewayName
	}
	args := []string{"run", "-d", "--name", name, "--network", h.cliNet,
		"-e", "HTTPS_PROXY=" + proxy,
		"-e", "HTTP_PROXY=" + proxy,
		"-e", "NO_PROXY=" + noProxy,
	}
	if !useGW {
		volume := realVolume(def.Name)
		if h.fakeProvider {
			// The self-test never touches the volume of the owner.
			volume = selftestVolume(def.Name)
		}
		args = append(args, "-v", volume+":/home/agent")
	} else if !h.fakeProvider {
		// omp holds only a placeholder; the real ZAI_API_KEY stays inside the
		// credential gateway container.
		args = append(args, "-e", "ZAI_API_KEY=gateway-managed")
	}
	for _, e := range def.RealEnv(h.harness) {
		args = append(args, "-e", e)
	}
	if h.fakeProvider {
		// The self-test: the CLI talks to the fake provider of the proof, which
		// sits on the internal network and needs no proxy. A real run sets no
		// gateway variable except omp's placeholder above.
		args = append(args, "-e", "ANTHROPIC_BASE_URL="+h.modelURL)
		for _, e := range realProviders[def.Name].FakeAuth {
			args = append(args, "-e", e)
		}
	}
	args = append(args, imagePrefix+"-"+def.Image, "sleep", "infinity")
	if _, errOut, err := h.d.run(ctx, nil, args...); err != nil {
		return nil, fmt.Errorf("start %s: %v: %s", name, err, errOut)
	}
	h.extra = append(h.extra, name)
	c := &container{name: name, image: imagePrefix + "-" + def.Image, d: h.d}
	if useGW && !h.fakeProvider {
		modelsYML := fmt.Sprintf("providers:\n  zai:\n    baseUrl: http://%s:8080/zai/api/anthropic\n    api: anthropic-messages\n    apiKey: ZAI_API_KEY\n", h.gatewayName)
		if err := c.writeFile(ctx, "/home/agent/.omp/agent/models.yml", modelsYML, "600"); err != nil {
			return nil, err
		}
	}
	if h.fakeProvider {
		// The self-test writes the configuration of the proof. A real run
		// writes nothing in the volume of the owner.
		if err := def.Prepare(ctx, c, h.harness, modeSafe); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// resetWork clears /work in the sandbox and writes the given files.
func (h *realHarness) resetWork(ctx context.Context, files map[string]string) error {
	if _, errOut, _, err := h.sb.exec(ctx, "rm -rf /work/* /work/.[!.]* /work/..?* 2>/dev/null || true", nil, 0); err != nil {
		return fmt.Errorf("reset /work: %v: %s", err, errOut)
	}
	for path, content := range files {
		if err := h.sb.write(ctx, "/work/"+path, content); err != nil {
			return err
		}
	}
	return nil
}

type realRunOpts struct {
	cancelIt    bool
	message     string
	messageWord string
}

// runReal runs one real check of a CLI.
func (h *realHarness) runReal(ctx context.Context, def cliDef, prompt string, b *budget) (*realRun, error) {
	return h.runRealWithOpts(ctx, def, prompt, b, realRunOpts{})
}

// runRealWithOpts runs one real check with optional mid-turn message or cancel.
func (h *realHarness) runRealWithOpts(ctx context.Context, def cliDef, prompt string, b *budget, opts realRunOpts) (*realRun, error) {
	c, err := h.startRealCLI(ctx, def)
	if err != nil {
		return nil, err
	}
	defer h.stopContainer(ctx, c)

	base := h.modelCalls()
	toolBase := len(h.tools.snapshot())
	evBase := len(h.rec.snapshotEvents())

	agent := def.New(c, h.harness, modeSafe)
	start := time.Now()
	if err := agent.Start(ctx, prompt); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	// Watch the run budget while the turn executes.
	stopped := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ticker.C:
				if err := b.spend(h.callsOf(agent)); err != nil {
					_ = agent.Cancel(ctx)
					h.tools.cancelAll("the factory reached the limit of the run")
					return
				}
			}
		}
	}()

	run := &realRun{}
	requestsBeforeMsg := 0
	if opts.message != "" {
		run.SentWhileRunning = waitForRunningCall(ctx, h.harness, 60*time.Second)
		if h.fakeProvider {
			requestsBeforeMsg = currentRequests(ctx, h.harness)
		}
		if run.SentWhileRunning {
			run.SendErr = agent.Send(ctx, opts.message)
			run.SentAt = time.Now()
		}
	}
	if opts.cancelIt {
		// Wait for the long command to start before cancelling.
		waitForRunningCall(ctx, h.harness, 60*time.Second)
		run.CancelSent = true
		run.CancelErr = agent.Cancel(ctx)
		time.Sleep(2 * time.Second)
		h.tools.cancelAll("the factory cancelled the turn")
		time.Sleep(2 * time.Second)
	}
	if w, ok := agent.(waitable); ok {
		select {
		case <-w.Done():
		case <-time.After(b.remaining()):
		}
	}
	close(stopped)
	res := agent.Result()
	_ = b.spend(h.callsOf(agent))
	allCalls := h.tools.snapshot()
	if toolBase <= len(allCalls) {
		run.CallsList = append([]toolCall(nil), allCalls[toolBase:]...)
	}
	run.Result = res
	run.ToolCalls = len(run.CallsList)
	run.Duration = time.Since(start)
	if evBase <= len(res.Events) {
		run.TurnEnd = firstTurnEnd(res.Events[evBase:])
	}
	if run.TurnEnd.IsZero() {
		run.TurnEnd = time.Now()
	}
	if st, err := h.state(ctx); err == nil {
		run.ProviderRequests = st.Requests
		run.AllTools = append([]string(nil), st.AllTools...)
		for _, r := range st.Reqs {
			run.RequestTools = append(run.RequestTools,
				fmt.Sprintf("%d %s tools=%v messages=%d", r.Index, r.Path, toolNames(r.Body), messageCount(r.Body)))
		}
		if opts.messageWord != "" && h.fakeProvider {
			arrived, _, _, _ := messageArrived(st, opts.messageWord, requestsBeforeMsg)
			run.ArrivedInProvider = arrived
		}
	}
	running := h.sb.sandboxCommandsRunning()
	run.CommandsRunning = len(running)
	run.Commands = running
	if u, ok := agent.(usageReporter); ok {
		_, run.TokensIn, run.TokensOut = u.Usage()
	}
	run.Calls = h.callsOf(agent) - base
	if !h.fakeProvider {
		h.reportedCalls += run.Calls
	}
	if c, ok := agent.(costReporter); ok {
		run.CostUSD, run.ContextUsed = c.Cost()
	}
	if mem, err := h.memUsage(ctx, c.name); err == nil {
		run.MemoryMiB = mem
	}
	return run, nil
}

// close removes everything the run created. The self-test leaves no volume
// behind.
func (h *realHarness) close(ctx context.Context) {
	h.harness.close(ctx)
	if h.fakeProvider {
		_, _, _ = h.d.run(ctx, nil, "volume", "rm", "-f", selftestVolume(h.cli))
	}
}

// seedFakeVolume creates the volume of a CLI with a fake login in it, so the
// real mode can be tested without any credential.
func seedFakeVolume(ctx context.Context, h *harness, cli string) error {
	volume := selftestVolume(cli)
	if _, _, err := h.d.run(ctx, nil, "volume", "create", volume); err != nil {
		return fmt.Errorf("create the volume %s: %w", volume, err)
	}
	marker := "CANARY-REAL-" + randomHex(8)
	path := "/home/agent/.fake-login"
	switch cli {
	case "claude":
		path = "/home/agent/.claude/.credentials.json"
	case "codex":
		path = "/home/agent/.codex/auth.json"
	case "omp":
		path = "/home/agent/.omp/agent/auth.json"
	case "agy":
		path = "/home/agent/.gemini/oauth_creds.json"
	}
	content := fmt.Sprintf("{\"note\":\"fake login of the self-test, not a credential\",\"marker\":%q}\n", marker)
	_, errOut, err := h.d.run(ctx, nil, "run", "--rm", "--user", "0:0", "-v", volume+":/home/agent",
		imagePrefix+"-sandbox", "sh", "-c",
		fmt.Sprintf("mkdir -p %q && rm -rf %q && printf '%%s' %q > %q && chown -R 1000:1000 /home/agent",
			filepath.Dir(path), path, content, path))
	if err != nil {
		return fmt.Errorf("write the fake login: %v: %s", err, errOut)
	}
	return nil
}

// toolNames are the tools a request offered to the model.
func toolNames(body string) []string {
	var req struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		return nil
	}
	out := make([]string, 0, len(req.Tools))
	for _, t := range req.Tools {
		out = append(out, t.Name)
	}
	return out
}

// messageCount is the number of messages of a request to the model.
func messageCount(body string) int {
	var req struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		return -1
	}
	return len(req.Messages)
}

// findAllowlist finds the allowlist of a CLI.
func findAllowlist(cli string) (string, error) {
	return findProofFile("AGENT_CLI_ALLOWLIST_DIR", "allowlist", cli+".yaml")
}

// fakeModelTurns is the number of turns served by the fake provider since the
// driver started. Returns 0 in real mode.
func (h *realHarness) fakeModelTurns() int {
	if !h.fakeProvider {
		return 0
	}
	st, err := h.state(context.Background())
	if err == nil {
		return st.ModelTurns
	}
	return 0
}

// callsOf returns the cumulative call count used for budget enforcement.
// In self-test mode it reads the fake provider's turn counter.
// In real mode it uses what each CLI reports per turn (never HTTP/2 proxy
// tunnel counts); maxTime remains the hard stop.
func (h *realHarness) callsOf(agent Agent) int {
	if h.fakeProvider {
		return h.fakeModelTurns()
	}
	n := 0
	if u, ok := agent.(usageReporter); ok {
		n, _, _ = u.Usage()
	}
	return h.reportedCalls + n
}

// egressCheck proves the route of the container of the CLI: it has no route
// of its own, it reaches the provider only through the egress proxy of the
// factory, and the proxy refuses the hosts that are not in the allowlist.
func (h *realHarness) egressCheck(ctx context.Context, def cliDef) map[string]any {
	provider := realProviders[def.Name].Host
	direct, _, _ := h.d.run(ctx, nil, "run", "--rm", "--network", h.cliNet,
		imagePrefix+"-claude", "curl", "-sS", "--max-time", "10", "-o", "/dev/null",
		"-w", "%{http_code}", "https://"+provider+"/v1/models")
	allowed, _, _ := h.d.run(ctx, nil, "run", "--rm", "--network", h.cliNet,
		imagePrefix+"-claude", "curl", "-sS", "--max-time", "10", "-o", "/dev/null",
		"-w", "%{http_code}", "-x", "http://"+h.proxyIP+":3128", "https://"+provider+"/v1/models")
	blocked, _, _ := h.d.run(ctx, nil, "run", "--rm", "--network", h.cliNet,
		imagePrefix+"-claude", "curl", "-sS", "--max-time", "10", "-o", "/dev/null",
		"-w", "%{http_code}", "-x", "http://"+h.proxyIP+":3128", "https://example.com/")
	return map[string]any{
		"provider":               provider,
		"direct_to_provider":     strings.TrimSpace(direct),
		"proxy_to_provider":      strings.TrimSpace(allowed),
		"proxy_to_other_host":    strings.TrimSpace(blocked),
		"no_route_without_proxy": strings.TrimSpace(direct) == "000",
		"provider_through_proxy": strings.TrimSpace(allowed) != "000",
		"other_host_blocked":     strings.TrimSpace(blocked) == "000",
	}
}

// parseRefusedHosts extracts sorted unique denied host names from egress proxy
// JSON audit logs.
func parseRefusedHosts(logs string) []string {
	seen := map[string]bool{}
	var hosts []string
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, `"action":"deny"`) {
			continue
		}
		var entry struct {
			Action string `json:"action"`
			Host   string `json:"host"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Action != "deny" || entry.Host == "" {
			continue
		}
		if !seen[entry.Host] {
			seen[entry.Host] = true
			hosts = append(hosts, entry.Host)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// refusedHosts reads the denied hosts from the egress proxy container logs.
func (h *realHarness) refusedHosts(ctx context.Context) []string {
	out, errOut, _ := h.d.run(ctx, nil, "logs", "--tail", "2000", h.prefix+"-egress")
	return parseRefusedHosts(out + "\n" + errOut)
}

// modelCalls returns the baseline count for one check.
func (h *realHarness) modelCalls() int {
	if h.fakeProvider {
		return h.fakeModelTurns()
	}
	return h.reportedCalls
}
