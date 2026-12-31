package nodeinstall

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// CheckResult is the outcome of one post-install verification check.
type CheckResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// VerifyOptions configures VerifyBright and VerifyHandover.
type VerifyOptions struct {
	Inventory       *Inventory
	BrightInventory *Inventory
	HandoverTSIP    string
	KnownHostsPath  string
	SSHKeyPath      string
	SkipBackupCheck bool
	Runner          CmdRunner
	Out             io.Writer
}

func tcpReachable(ctx context.Context, addr string, timeout time.Duration) bool {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// VerifyBright runs the runbook verification table automatically after install/update.
func VerifyBright(ctx context.Context, opts VerifyOptions) ([]CheckResult, error) {
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	inv := opts.Inventory
	pubIP := inv.String("bright_public_ip")
	tsIP := inv.String("bright_tailnet_ip")
	idom := inv.String("internal_domain")

	var checks []CheckResult
	record := func(name string, passed bool, detail string) {
		checks = append(checks, CheckResult{Name: name, Passed: passed, Detail: detail})
		mark := "PASS"
		if !passed {
			mark = "FAIL"
		}
		fmt.Fprintf(opts.Out, "  [%s] %s: %s\n", mark, name, detail)
	}

	sshRun := func(cmd string) (string, string, error) {
		args := append(sshBaseArgs(opts.KnownHostsPath, opts.SSHKeyPath, true), DefaultSSHUser+"@"+tsIP, cmd)
		return opts.Runner(ctx, "ssh", args, nil, nil)
	}

	// 1. Tailnet SSH.
	_, _, sshErr := sshRun("true")
	record("tailnet-ssh", sshErr == nil, fmt.Sprintf("ops@%s reachable", tsIP))

	// 2. Public ports: 22 closed, 443 open.
	if pubIP != "" {
		sshOpen := tcpReachable(ctx, net.JoinHostPort(pubIP, "22"), 3*time.Second)
		record("public-ssh-closed", !sshOpen, fmt.Sprintf("%s:22 closed=%v", pubIP, !sshOpen))
		httpsOpen := tcpReachable(ctx, net.JoinHostPort(pubIP, "443"), 3*time.Second)
		record("public-https-open", httpsOpen, fmt.Sprintf("%s:443 open=%v", pubIP, httpsOpen))
	}

	// 3. Headscale nodes: bright holds bright_tailnet_ip with tag:bright.
	nodes, err := listHeadscaleNodes(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, tsIP)
	if err != nil {
		record("headscale-nodes", false, err.Error())
	} else {
		found := false
		for _, n := range nodes {
			if n.ipv4() == tsIP && contains(n.Tags, "tag:bright") {
				found = true
				break
			}
		}
		record("headscale-nodes", found, fmt.Sprintf("bright holds %s with tag:bright (%d node(s) total)", tsIP, len(nodes)))
	}

	// 4. Platform containers running (and healthy when factory enabled).
	psOut, _, psErr := sshRun("sudo -n docker ps --filter label=com.docker.compose.project=aitown-bright --format '{{.Names}} {{.Status}}'")
	if psErr != nil {
		record("containers", false, psErr.Error())
	} else {
		lines := nonEmptyLines(psOut)
		unhealthy := 0
		for _, l := range lines {
			if strings.Contains(strings.ToLower(l), "unhealthy") || strings.Contains(strings.ToLower(l), "restarting") {
				unhealthy++
			}
		}
		minCount := 6
		if inv.Bool("bright_factory_enabled") {
			minCount = 12
		}
		ok := len(lines) >= minCount && unhealthy == 0
		record("containers", ok, fmt.Sprintf("%d running, %d unhealthy/restarting (expected >=%d)", len(lines), unhealthy, minCount))
	}

	// 5. Metrics query endpoint on loopback.
	mOut, _, mErr := sshRun("curl -fsS -m 5 'http://127.0.0.1:8428/api/v1/query?query=up'")
	record("metrics-endpoint", mErr == nil && strings.Contains(mOut, `"status":"success"`), "VictoriaMetrics /api/v1/query answers")

	// 6. Factory HTTPS + HSTS when enabled.
	if inv.Bool("bright_factory_enabled") && idom != "" {
		ok, detail := checkFactoryHTTPS(ctx, "factory."+idom, tsIP)
		record("factory-https", ok, detail)
	}

	// 7. Backup and restore drill.
	if !opts.SkipBackupCheck {
		_, bErrStr, bErr := sshRun("sudo -n systemctl start aitown-bright-backup && sudo -n /usr/local/sbin/aitown-bright-restore-drill")
		if bErr != nil {
			record("backup-restore-drill", false, fmt.Sprintf("failed: %s", strings.TrimSpace(bErrStr)))
		} else {
			record("backup-restore-drill", true, "RESTORE DRILL OK")
		}
	}

	for _, c := range checks {
		if !c.Passed {
			return checks, fmt.Errorf("verification failed on check %q: %s", c.Name, c.Detail)
		}
	}
	return checks, nil
}

// VerifyHandover runs the runbook verification table automatically after install/update.
func VerifyHandover(ctx context.Context, opts VerifyOptions) ([]CheckResult, error) {
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	inv := opts.Inventory
	pubIP := inv.PublicIP()
	if pubIP == "" {
		pubIP = inv.String("ansible_host")
	}
	hoTS := opts.HandoverTSIP
	brightTS := inv.String("bright_tailnet_ip")

	var checks []CheckResult
	record := func(name string, passed bool, detail string) {
		checks = append(checks, CheckResult{Name: name, Passed: passed, Detail: detail})
		mark := "PASS"
		if !passed {
			mark = "FAIL"
		}
		fmt.Fprintf(opts.Out, "  [%s] %s: %s\n", mark, name, detail)
	}

	sshHO := func(cmd string) (string, string, error) {
		args := append(sshBaseArgs(opts.KnownHostsPath, opts.SSHKeyPath, true), DefaultSSHUser+"@"+hoTS, cmd)
		return opts.Runner(ctx, "ssh", args, nil, nil)
	}

	// 1. Tailnet SSH.
	_, _, sshErr := sshHO("true")
	record("tailnet-ssh", sshErr == nil, fmt.Sprintf("ops@%s reachable", hoTS))

	// 2. Public ports: 22 closed, 443 open.
	if pubIP != "" && !strings.HasPrefix(pubIP, "100.") {
		sshOpen := tcpReachable(ctx, net.JoinHostPort(pubIP, "22"), 3*time.Second)
		record("public-ssh-closed", !sshOpen, fmt.Sprintf("%s:22 closed=%v", pubIP, !sshOpen))
		httpsOpen := tcpReachable(ctx, net.JoinHostPort(pubIP, "443"), 3*time.Second)
		record("public-https-open", httpsOpen, fmt.Sprintf("%s:443 open=%v", pubIP, httpsOpen))
	}

	// 3. Handover platform compose services (3 running).
	psOut, _, psErr := sshHO("sudo -n docker compose --project-directory /opt/aitown/handover ps --status running --services")
	if psErr != nil {
		record("services", false, psErr.Error())
	} else {
		svcs := nonEmptyLines(psOut)
		record("services", len(svcs) >= 3, fmt.Sprintf("%d/3 running (%s)", len(svcs), strings.Join(svcs, ", ")))
	}

	// 4. Deployer unit runs without error.
	_, dErrStr, dErr := sshHO("sudo -n systemctl start aitown-deployer")
	record("deployer", dErr == nil, firstNonEmpty(strings.TrimSpace(dErrStr), "aitown-deployer exited 0"))

	// 5. MagicDNS resolution of handover.<internal_domain> to hoTS.
	if opts.BrightInventory != nil {
		if idom := opts.BrightInventory.String("internal_domain"); idom != "" {
			name := "handover." + idom
			dnsOK := false
			lastDetail := ""
		dnsLoop:
			for attempt := 0; attempt < 15; attempt++ {
				out, errOut, err := sshHO("sudo -n tailscale dns query " + name + " A")
				if err == nil && strings.Contains(out, hoTS) {
					dnsOK = true
					break
				}
				lastDetail = firstNonEmpty(strings.TrimSpace(errOut), strings.TrimSpace(out))
				select {
				case <-ctx.Done():
					break dnsLoop
				case <-time.After(2 * time.Second):
				}
			}
			detail := fmt.Sprintf("%s resolves to %s", name, hoTS)
			if !dnsOK && lastDetail != "" {
				detail = fmt.Sprintf("%s (got: %s)", detail, lastDetail)
			}
			record("dns-handover", dnsOK, detail)
		}
	}

	// 6. Metrics arriving in bright's VictoriaMetrics.
	if brightTS != "" {
		metricsOK := false
	metricsLoop:
		for attempt := 0; attempt < 30; attempt++ {
			args := append(sshBaseArgs(opts.KnownHostsPath, opts.SSHKeyPath, true), DefaultSSHUser+"@"+brightTS,
				"curl -fsS -m 5 'http://127.0.0.1:8428/api/v1/query?query=up%7Bnode_role%3D%22handover%22%7D'")
			out, _, err := opts.Runner(ctx, "ssh", args, nil, nil)
			if err == nil && strings.Contains(out, `"result":[{`) {
				metricsOK = true
				break
			}
			select {
			case <-ctx.Done():
				break metricsLoop
			case <-time.After(5 * time.Second):
			}
		}
		record("metrics-arrived", metricsOK, "up{node_role=\"handover\"} present in bright VictoriaMetrics")
	}

	// 7. Backup unit.
	if !opts.SkipBackupCheck {
		_, bErrStr, bErr := sshHO("sudo -n systemctl start aitown-handover-backup")
		record("backup", bErr == nil, firstNonEmpty(strings.TrimSpace(bErrStr), "aitown-handover-backup exited 0"))
	}

	for _, c := range checks {
		if !c.Passed {
			return checks, fmt.Errorf("verification failed on check %q: %s", c.Name, c.Detail)
		}
	}
	return checks, nil
}

func checkFactoryHTTPS(ctx context.Context, hostname, tailnetIP string) (bool, string) {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: hostname, MinVersion: tls.VersionTLS12},
		DialContext: func(c context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(c, network, net.JoinHostPort(tailnetIP, "443"))
		},
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+hostname+"/", nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	hsts := resp.Header.Get("Strict-Transport-Security")
	ok := resp.StatusCode < 500 && strings.Contains(strings.ToLower(hsts), "max-age=")
	return ok, fmt.Sprintf("HTTP %d, HSTS=%q", resp.StatusCode, hsts)
}

// BrightManualSteps lists what only a person can do after installing bright.
func BrightManualSteps(inv *Inventory) []string {
	tsIP := inv.String("bright_tailnet_ip")
	if tsIP == "" {
		tsIP = DefaultBrightTailnetIP
	}
	idom := inv.String("internal_domain")
	steps := []string{
		fmt.Sprintf("Add a phone or extra device (on bright): ssh ops@%s 'sudo docker exec aitown-headscale headscale preauthkeys create --user 1 --tags tag:workstation --expiration 1h'", tsIP),
	}
	if inv.Bool("bright_factory_enabled") {
		steps = append(steps,
			fmt.Sprintf("Sign Claude CLI in: ssh -t ops@%s 'sudo docker exec -it aitown-hermes claude auth login'", tsIP),
			fmt.Sprintf("Sign Codex CLI in:  ssh -t ops@%s 'sudo docker exec -it aitown-hermes hermes model'", tsIP),
			fmt.Sprintf("Open https://factory.%s and connect your first project from the dashboard.", idom),
		)
	}
	if inv.Bool("bright_watchdog_enabled") {
		steps = append(steps,
			"Ensure BOTH bright_watchdog_send_key and handover_watchdog_send_key are set in the watchdog Worker before the servers report (see docs/v2/external-resources.md).",
		)
	}
	return steps
}

// HandoverManualSteps lists what only a person can do after installing handover.
func HandoverManualSteps(inv *Inventory) []string {
	steps := []string{
		"Verify public product sites resolve and answer over HTTPS.",
		"Confirm the deploy repository contains the node's age public key (printed by `aitown node secrets handover`).",
	}
	if inv.Bool("handover_watchdog_enabled") {
		steps = append(steps,
			"Ensure BOTH bright_watchdog_send_key and handover_watchdog_send_key are set in the watchdog Worker before the servers report (see docs/v2/external-resources.md).",
		)
	}
	return steps
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// FormatInstallJSON marshals an InstallResult cleanly (for --json output).
func FormatInstallJSON(r *InstallResult) ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}
