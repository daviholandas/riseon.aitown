package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
	cli     string
	proxyIP string
	// fakeProvider is the self-test of the real mode: the volume of the CLI
	// holds a fake login and the provider is the fake one of the proof. It
	// proves the plumbing without any credential; it says nothing about the
	// real provider.
	fakeProvider bool
}

// newRealHarness starts the sandbox, the sidecar and the egress proxy of one
// real run.
func newRealHarness(ctx context.Context, prefix, cli string) (*realHarness, error) {
	return newRealHarnessWith(ctx, prefix, cli, false)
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
	allowlist, err := filepath.Abs(filepath.Join("..", "allowlist", cli+".yaml"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(allowlist); err != nil {
		return nil, fmt.Errorf("allowlist of %s: %w", cli, err)
	}
	proxy := prefix + "-egress"
	if _, errOut, err := h.d.run(ctx, nil, "run", "-d", "--name", proxy,
		"--network", h.cliNet,
		"-v", allowlist+":/etc/aitown/egress-allowlist.yaml:ro",
		"-e", "EGRESS_PROXY_LISTEN=:3128",
		"-e", "EGRESS_ALLOWLIST_PATH=/etc/aitown/egress-allowlist.yaml",
		imagePrefix+"-egress-proxy"); err != nil {
		return nil, fmt.Errorf("start egress proxy: %v: %s", err, errOut)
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
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + rh.proxyIP + ":3128/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return rh, nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, fmt.Errorf("the egress proxy of %s did not answer", cli)
}

// startRealCLI starts the container of a CLI in a real run: it mounts only the
// volume of that CLI and it reaches the provider through the proxy.
func (h *realHarness) startRealCLI(ctx context.Context, def cliDef) (*container, error) {
	name := fmt.Sprintf("%s-%s-real", h.prefix, def.Name)
	volume := realVolume(def.Name)
	proxy := "http://" + h.proxyIP + ":3128"
	noProxy := ""
	if h.fakeProvider {
		// The fake provider is inside the internal network: it is reached
		// without the proxy.
		noProxy = h.modelHost
	}
	args := []string{"run", "-d", "--name", name, "--network", h.cliNet,
		"-v", volume + ":/home/agent",
		"-e", "HTTPS_PROXY=" + proxy,
		"-e", "HTTP_PROXY=" + proxy,
		"-e", "NO_PROXY=" + noProxy,
	}
	for _, e := range def.RealEnv(h.harness) {
		args = append(args, "-e", e)
	}
	if h.fakeProvider {
		// The self-test: the CLI talks to the fake provider of the proof, which
		// sits on the internal network and needs no proxy. A real run sets no
		// gateway variable at all.
		args = append(args, "-e", "ANTHROPIC_BASE_URL="+h.modelURL,
			"-e", "NO_PROXY="+h.modelHost)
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
	if h.fakeProvider {
		// The self-test writes the configuration of the proof. A real run
		// writes nothing in the volume of the owner.
		if err := def.Prepare(ctx, c, h.harness, modeSafe); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// runReal runs one real check of a CLI.
func (h *realHarness) runReal(ctx context.Context, def cliDef, prompt string, b *budget) (*realRun, error) {
	return h.runRealWith(ctx, def, prompt, b, false)
}

// runRealWith runs one real check. With cancelIt the turn is interrupted
// while it works.
func (h *realHarness) runRealWith(ctx context.Context, def cliDef, prompt string, b *budget, cancelIt bool) (*realRun, error) {
	c, err := h.startRealCLI(ctx, def)
	if err != nil {
		return nil, err
	}
	defer h.stopContainer(ctx, c)

	agent := def.New(c, h.harness, modeSafe)
	start := time.Now()
	if err := agent.Start(ctx, prompt); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	// The limit of the run is watched while it works: the turn is stopped
	// when the run has used too many calls to the provider or too much time.
	// The calls of this check start after the calls of the previous ones.
	base := b.calls
	stopped := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ticker.C:
				if err := b.spend(base + h.callsOf(agent)); err != nil {
					_ = agent.Cancel(ctx)
					h.tools.cancelAll("the factory reached the limit of the run")
					return
				}
			}
		}
	}()

	if cancelIt {
		// The cancel check: the turn is interrupted while it works and
		// nothing of it keeps running in the sandbox.
		waitForRunningCall(ctx, h.harness, 60*time.Second)
		_ = agent.Cancel(ctx)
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
	// The calls the CLI made after the last tick still count.
	_ = b.spend(base + h.callsOf(agent))
	run := &realRun{
		Result:    res,
		ToolCalls: len(h.tools.snapshot()),
		Duration:  time.Since(start),
	}
	if st, err := h.state(ctx); err == nil {
		run.ProviderRequests = st.Requests
		run.FakeNotes = st.Notes
		run.FakeSteps = st.Steps
		for _, r := range st.Reqs {
			run.RequestTools = append(run.RequestTools,
				fmt.Sprintf("%d %s tools=%v messages=%d body=%s", r.Index, r.Path, toolNames(r.Body), messageCount(r.Body), truncate(r.Body, 1500)))
		}
	}
	running := h.sb.sandboxCommandsRunning()
	run.CommandsRunning = len(running)
	run.Commands = running
	if u, ok := agent.(usageReporter); ok {
		run.Calls, run.TokensIn, run.TokensOut = u.Usage()
	}
	if mem, err := h.memUsage(ctx, c.name); err == nil {
		run.MemoryMiB = mem
	}
	return run, nil
}

// seedFakeVolume creates the volume of a CLI with a fake login in it, so the
// real mode can be tested without any credential.
func seedFakeVolume(ctx context.Context, h *harness, cli string) error {
	volume := realVolume(cli)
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

// callsOf is the number of calls the CLI made to its provider.
//
// The CLI reports the calls of its own turn. The fake provider of the proof
// counts the requests it served, and the egress proxy counts the tunnels it
// allowed.
func (h *realHarness) callsOf(agent Agent) int {
	if u, ok := agent.(usageReporter); ok {
		if calls, _, _ := u.Usage(); calls > 0 {
			return calls
		}
	}
	if h.fakeProvider {
		st, err := h.state(context.Background())
		if err == nil {
			return st.Requests
		}
	}
	out, _, _ := h.d.run(context.Background(), nil, "logs", "--tail", "500", h.prefix+"-egress")
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, `"action":"allow"`) {
			n++
		}
	}
	return n
}
