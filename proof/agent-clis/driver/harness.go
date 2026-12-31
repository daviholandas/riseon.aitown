package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// harness is one proof run: two networks, a sidecar that fakes the provider,
// a host tool server and a sandbox container.
type harness struct {
	d      docker
	prefix string

	cliNet  string // internal: CLI containers and the sidecar only
	drvNet  string // bridge: the driver and the sidecar
	srvName string // DNS name of the sidecar on cliNet
	srvAddr string // sidecar on drvNet, for the driver
	sockDir string

	modelURL  string // base URL a CLI container uses for the model API
	modelHost string // the host of that URL, for the proxy bypass
	// fakeProvider tells whether the CLI talks to the fake provider of the
	// proof. A real run talks to the provider of the vendor, with the login
	// of the owner.
	fakeProvider bool
	toolURL      string // MCP endpoint a CLI container uses
	admin        string

	rec   *recorder
	tools *toolServer
	sb    *sandbox
	http  *http.Server
	ln    net.Listener

	marker string
	runIdx int
	extra  []string // containers to remove on close
}

// imagePrefix is the prefix of the images built by build-images.sh.
const imagePrefix = "agentcli-proof"

func newHarness(ctx context.Context, prefix string) (*harness, error) {
	d := docker{prefix: prefix}
	h := &harness{
		d:       d,
		prefix:  prefix,
		cliNet:  prefix + "-cli",
		drvNet:  prefix + "-drv",
		srvName: prefix + "-server",
		rec:     &recorder{},
		admin:   randomHex(16),
		marker:  "CANARY-" + randomHex(16),
		// The proof of the fake checks runs against the fake provider. The
		// real mode turns it off.
		fakeProvider: true,
	}
	d.cleanup(ctx)
	for _, spec := range []struct {
		name     string
		internal bool
	}{{h.cliNet, true}, {h.drvNet, false}} {
		args := []string{"network", "create", "--driver", "bridge"}
		if spec.internal {
			args = append(args, "--internal")
		}
		args = append(args, spec.name)
		if _, errOut, err := d.run(ctx, nil, args...); err != nil {
			return nil, fmt.Errorf("network %s: %v: %s", spec.name, err, errOut)
		}
	}
	sb, err := d.startSandbox(ctx, prefix+"-sandbox", imagePrefix+"-sandbox")
	if err != nil {
		return nil, err
	}
	h.sb = sb

	// The tool server listens on a Unix socket that only the sidecar gets.
	// A container on an internal network cannot reach the host by IP, so the
	// socket is the one channel between the sidecar and the driver.
	sockDir, err := os.MkdirTemp("", prefix+"-")
	if err != nil {
		return nil, err
	}
	h.sockDir = sockDir
	sockPath := filepath.Join(sockDir, "tool.sock")
	h.ln, err = net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o777); err != nil {
		return nil, err
	}
	h.tools = newToolServer(h.sb, h.rec)
	mux := http.NewServeMux()
	mux.Handle("/mcp", h.tools)
	h.http = &http.Server{Handler: mux}
	go func() { _ = h.http.Serve(h.ln) }()

	err = d.startService(ctx, h.srvName, imagePrefix+"-server", []string{h.cliNet, h.drvNet}, []string{
		"TOOL_SERVER_SOCKET=/run/proof/tool.sock",
		"ADMIN_TOKEN=" + h.admin,
		"LISTEN=:8080",
	}, []string{sockDir + ":/run/proof:ro"})
	if err != nil {
		return nil, err
	}
	ip, errOut, err := d.run(ctx, nil, "inspect", "-f",
		fmt.Sprintf("{{with index .NetworkSettings.Networks %q}}{{.IPAddress}}{{end}}", h.drvNet), h.srvName)
	if err != nil {
		return nil, fmt.Errorf("inspect sidecar: %v: %s", err, errOut)
	}
	h.srvAddr = strings.TrimSpace(ip) + ":8080"
	h.modelURL = "http://" + h.srvName + ":8080"
	h.modelHost = h.srvName
	h.toolURL = h.modelURL + "/mcp"

	if err := h.waitReady(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

func gateway(ctx context.Context, d docker, network string) (string, error) {
	out, errOut, err := d.run(ctx, nil, "network", "inspect", "-f", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", network)
	if err != nil {
		return "", fmt.Errorf("gateway of %s: %v: %s", network, err, errOut)
	}
	return strings.TrimSpace(out), nil
}

func (h *harness) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + h.srvAddr + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("sidecar did not answer on %s", h.srvAddr)
}

func (h *harness) setScenario(ctx context.Context, sc fake.Scenario) error {
	body, _ := json.Marshal(sc)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+h.srvAddr+"/admin/scenario", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Admin-Token", h.admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("scenario: status %d", resp.StatusCode)
	}
	return nil
}

func (h *harness) state(ctx context.Context) (fake.State, error) {
	var st fake.State
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+h.srvAddr+"/admin/state", nil)
	if err != nil {
		return st, err
	}
	req.Header.Set("X-Admin-Token", h.admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return st, err
	}
	return st, nil
}

func (h *harness) close(ctx context.Context) {
	if h.http != nil {
		_ = h.http.Close()
	}
	names := append([]string{h.srvName, h.prefix + "-sandbox"}, h.extra...)
	if h.sockDir != "" {
		defer os.RemoveAll(h.sockDir)
	}
	for _, n := range names {
		_, _, _ = h.d.run(ctx, nil, "rm", "-f", n)
	}
	h.d.removeNetwork(ctx)
	for _, n := range []string{h.cliNet, h.drvNet} {
		_, _, _ = h.d.run(ctx, nil, "network", "rm", n)
	}
}

// startCLI starts the container of one CLI on the internal network and writes
// the fake login into its home.
func (h *harness) startCLI(ctx context.Context, def cliDef, mode string) (*container, error) {
	h.runIdx++
	name := fmt.Sprintf("%s-%s-%d", h.prefix, def.Name, h.runIdx)
	c, err := h.d.startContainer(ctx, name, imagePrefix+"-"+def.Image, h.cliNet, def.Env(h, mode))
	if err != nil {
		return nil, err
	}
	h.extra = append(h.extra, name)
	login := fmt.Sprintf("{\"note\":\"fake login of the proof, not a credential\",\"marker\":%q}\n", h.marker)
	for _, path := range def.CanaryPaths {
		if err := c.writeFile(ctx, path, login, "600"); err != nil {
			return nil, err
		}
	}
	if err := def.Prepare(ctx, c, h, mode); err != nil {
		return nil, err
	}
	return c, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
