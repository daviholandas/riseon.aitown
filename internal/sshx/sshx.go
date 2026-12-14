// Package sshx wraps SSH execution and strict out-of-band host-key trust for Hub & Spoke nodes.
package sshx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

// Target selects a managed infrastructure host.
type Target string

const (
	TargetHub   Target = "hub"
	TargetSpoke Target = "spoke"
)

// Endpoint describes an SSH destination.
type Endpoint struct {
	Target Target
	Host   string
	User   string
	Port   int
}

// CommandRunner executes a local subprocess and can be stubbed in unit tests.
type CommandRunner func(ctx context.Context, name string, args []string, stdin io.Reader) (stdout string, stderr string, err error)

// Client manages hardened SSH invocations against Hub and Spoke nodes.
type Client struct {
	Endpoints      map[Target]Endpoint
	KeyPath        string
	KnownHostsPath string
	RunCmd         CommandRunner
}

// NewClient constructs a hardened SSH client from Config.
func NewClient(cfg config.Config) *Client {
	hubPort := cfg.Hub.Port
	if hubPort == 0 {
		hubPort = cfg.SSH.Port
	}
	spokePort := cfg.Spoke.Port
	if spokePort == 0 {
		spokePort = cfg.SSH.Port
	}
	return &Client{
		Endpoints: map[Target]Endpoint{
			TargetHub: {
				Target: TargetHub,
				Host:   cfg.Hub.EffectiveHost(),
				User:   cfg.Hub.SSHUser,
				Port:   hubPort,
			},
			TargetSpoke: {
				Target: TargetSpoke,
				Host:   cfg.Spoke.EffectiveHost(),
				User:   cfg.Spoke.SSHUser,
				Port:   spokePort,
			},
		},
		KeyPath:        config.ExpandTilde(cfg.SSH.KeyPath),
		KnownHostsPath: config.ExpandTilde(cfg.SSH.KnownHostsPath),
		RunCmd:         defaultRunner,
	}
}

func defaultRunner(ctx context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if stdin != nil {
		cmd.Stdin = stdin
	}
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// EndpointFor resolves a Target into its configured Endpoint.
func (c *Client) EndpointFor(target Target) (Endpoint, error) {
	ep, ok := c.Endpoints[target]
	if !ok {
		return Endpoint{}, fmt.Errorf("unknown SSH target %q", target)
	}
	if strings.TrimSpace(ep.Host) == "" {
		return Endpoint{}, fmt.Errorf("target %q has empty host", target)
	}
	if strings.TrimSpace(ep.User) == "" {
		ep.User = "ops"
	}
	if ep.Port <= 0 {
		ep.Port = 22
	}
	return ep, nil
}

// BaseArgs builds fail-closed SSH CLI flags with StrictHostKeyChecking=yes.
func (c *Client) BaseArgs(ep Endpoint) []string {
	args := []string{
		"-o", "StrictHostKeyChecking=yes",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-p", strconv.Itoa(ep.Port),
	}
	if strings.TrimSpace(c.KnownHostsPath) != "" {
		args = append(args, "-o", "UserKnownHostsFile="+c.KnownHostsPath)
	}
	if strings.TrimSpace(c.KeyPath) != "" {
		args = append(args, "-i", c.KeyPath, "-o", "IdentitiesOnly=yes")
	}
	return args
}

// StartSpokeK3sTunnel opens a pinned SSH local port-forward to a K3s service on the Spoke node
// and returns the local loopback HTTP URL plus a cleanup function that closes the tunnel.
func StartSpokeK3sTunnel(ctx context.Context, client *Client, namespace, resource string, targetPort int) (string, func(), error) {
	if client == nil {
		return "", nil, errors.New("SSH client is required")
	}
	ep, err := client.EndpointFor(TargetSpoke)
	if err != nil {
		return "", nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("allocate local tunnel port: %w", err)
	}
	localPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	remotePort := 13000 + (localPort % 1000)

	fwdCtx, cancel := context.WithCancel(ctx)
	args := client.BaseArgs(ep)
	args = append(args,
		"-o", "ExitOnForwardFailure=yes",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", localPort, remotePort),
		ep.User+"@"+ep.Host,
		"--",
		fmt.Sprintf("sudo -n k3s kubectl -n %s port-forward --address 127.0.0.1 %s %d:%d", namespace, resource, remotePort, targetPort),
	)
	cmd := exec.CommandContext(fwdCtx, "ssh", args...)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		cancel()
		return "", nil, fmt.Errorf("start SSH tunnel to Spoke %s/%s: %w", namespace, resource, err)
	}
	cleanup := func() {
		cancel()
		_ = cmd.Wait()
	}
	return fmt.Sprintf("http://127.0.0.1:%d", localPort), cleanup, nil
}

// Run executes a remote command on target and returns stdout.
func (c *Client) Run(ctx context.Context, target Target, remoteCmd string) (string, error) {
	return c.RunWithInput(ctx, target, nil, remoteCmd)
}

// RunWithInput streams stdin to a remote command over hardened SSH.
func (c *Client) RunWithInput(ctx context.Context, target Target, stdin io.Reader, remoteCmd string) (string, error) {
	ep, err := c.EndpointFor(target)
	if err != nil {
		return "", err
	}
	runner := c.RunCmd
	if runner == nil {
		runner = defaultRunner
	}
	args := append(c.BaseArgs(ep), ep.User+"@"+ep.Host, "--", remoteCmd)
	stdout, stderr, err := runner(ctx, "ssh", args, stdin)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = err.Error()
		}
		return stdout, fmt.Errorf("ssh %s (%s): %w (%s)", target, ep.Host, err, detail)
	}
	return stdout, nil
}

// RunStream executes a remote command writing directly to caller stdout/stderr.
func (c *Client) RunStream(ctx context.Context, target Target, stdout, stderr io.Writer, remoteCmd string) error {
	ep, err := c.EndpointFor(target)
	if err != nil {
		return err
	}
	args := append(c.BaseArgs(ep), ep.User+"@"+ep.Host, "--", remoteCmd)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ssh stream %s: %w", target, err)
	}
	return nil
}

// ExecInteractive opens an interactive SSH session using the user's terminal streams.
func (c *Client) ExecInteractive(ctx context.Context, target Target, remoteCmd string) error {
	ep, err := c.EndpointFor(target)
	if err != nil {
		return err
	}
	args := []string{
		"-o", "StrictHostKeyChecking=yes",
		"-o", "ConnectTimeout=15",
		"-p", strconv.Itoa(ep.Port),
	}
	if strings.TrimSpace(c.KnownHostsPath) != "" {
		args = append(args, "-o", "UserKnownHostsFile="+c.KnownHostsPath)
	}
	if strings.TrimSpace(c.KeyPath) != "" {
		args = append(args, "-i", c.KeyPath, "-o", "IdentitiesOnly=yes")
	}
	if strings.TrimSpace(remoteCmd) != "" {
		args = append(args, "-t", ep.User+"@"+ep.Host, remoteCmd)
	} else {
		args = append(args, ep.User+"@"+ep.Host)
	}
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ssh interactive %s: %w", target, err)
	}
	return nil
}

// VerifyAndTrustHostKey scans the remote SSH host key, verifies its SHA-256 fingerprint
// against expectedFingerprint, and persists it into knownHostsPath (0600).
// Never auto-trusts: fails closed if no scanned key matches expectedFingerprint.
func VerifyAndTrustHostKey(
	ctx context.Context,
	host string,
	port int,
	expectedFingerprint string,
	knownHostsPath string,
	runner ...CommandRunner,
) error {
	host = strings.TrimSpace(host)
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	if host == "" {
		return errors.New("host is required")
	}
	if !strings.HasPrefix(expectedFingerprint, "SHA256:") || len(expectedFingerprint) < 20 {
		return fmt.Errorf("expected SHA256:<base64> fingerprint, got %q", expectedFingerprint)
	}
	if port <= 0 {
		port = 22
	}
	execFn := defaultRunner
	if len(runner) > 0 && runner[0] != nil {
		execFn = runner[0]
	}

	args := []string{"-T", "10", "-p", strconv.Itoa(port), host}
	stdout, stderr, err := execFn(ctx, "ssh-keyscan", args, nil)
	if err != nil {
		return fmt.Errorf("ssh-keyscan %s: %w (%s)", host, err, strings.TrimSpace(stderr))
	}

	matched, seenFPs, err := filterKeysByFingerprint(stdout, expectedFingerprint)
	if err != nil {
		return err
	}
	if len(matched) == 0 {
		return fmt.Errorf("host key fingerprint mismatch for %s: expected %s, saw %v", host, expectedFingerprint, seenFPs)
	}

	dest := config.ExpandTilde(knownHostsPath)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return fmt.Errorf("mkdir known_hosts dir: %w", err)
	}
	var existing string
	if raw, readErr := os.ReadFile(dest); readErr == nil {
		existing = string(raw)
	}
	hostPrefix := host
	if port != 22 {
		hostPrefix = fmt.Sprintf("[%s]:%d", host, port)
	}
	var kept []string
	for _, line := range strings.Split(strings.TrimSpace(existing), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == hostPrefix {
			continue
		}
		kept = append(kept, line)
	}
	kept = append(kept, matched...)
	content := strings.Join(kept, "\n") + "\n"
	if err := os.WriteFile(dest, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write known_hosts: %w", err)
	}
	return nil
}

func filterKeysByFingerprint(scanOutput, expectedFP string) ([]string, []string, error) {
	var matched []string
	var seen []string
	for _, rawLine := range strings.Split(scanOutput, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, _, pk, _, _, err := ssh.ParseKnownHosts([]byte(line))
		if err != nil {
			continue
		}
		fp := ssh.FingerprintSHA256(pk)
		seen = append(seen, fp)
		if fp == expectedFP {
			matched = append(matched, line)
		}
	}
	return matched, seen, nil
}
