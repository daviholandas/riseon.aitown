package nodeinstall

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

const resticImage = "docker.io/restic/restic:0.20.0@sha256:93999df80d4ac6cb148e82d2ef1fe6a81996f17ff535e772723538211b31555a"

// InstallOptions configures InstallBright and InstallHandover.
type InstallOptions struct {
	Server           string
	ConfigDir        string
	BrightDir        string // sibling bright config dir (for handover)
	RepoDir          string
	Restore          bool
	ConfirmRestore   string // snapshot ID or "bright" to confirm old server is off non-interactively
	RevFlag          string // "", "latest", or 40-hex SHA
	AllowDowngrade   bool
	SkipImageResolve bool
	SkipDNSCheck     bool
	SkipSizeCheck    bool
	SkipBackupCheck  bool
	AcceptHostKey    string
	KnownHostsPath   string
	SSHKeyPath       string
	NonInteractive   bool
	In               io.Reader
	Out              io.Writer
	Runner           CmdRunner
}

// InstallResult summarizes a completed install or update.
type InstallResult struct {
	Server         string        `json:"server"`
	Mode           string        `json:"mode"`
	Duration       time.Duration `json:"duration"`
	TailnetIP      string        `json:"tailnet_ip"`
	Checks         []CheckResult `json:"checks"`
	ManualSteps    []string      `json:"manual_steps"`
	ImageRevision  string        `json:"image_revision,omitempty"`
	RestoreSnapID  string        `json:"restore_snapshot_id,omitempty"`
	HandoverIPSync bool          `json:"handover_ip_synced,omitempty"`
}

// RestoreSnapshot describes one restic snapshot candidate.
type RestoreSnapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Tags     []string  `json:"tags"`
}

// InstallBright runs preflight, optional restore confirmation, image resolution, phase 1a,
// workstation enrollment, ssh_lockdown, phase 2 + watchdog, verification, and manual steps.
func InstallBright(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	start := time.Now()
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}

	pre, err := RunPreflight(ctx, PreflightOptions{
		Server:         ServerBright,
		ConfigDir:      opts.ConfigDir,
		Restore:        opts.Restore,
		SkipDNSCheck:   opts.SkipDNSCheck,
		SkipSizeCheck:  opts.SkipSizeCheck,
		AcceptHostKey:  opts.AcceptHostKey,
		KnownHostsPath: opts.KnownHostsPath,
		SSHKeyPath:     opts.SSHKeyPath,
		NonInteractive: opts.NonInteractive,
		In:             opts.In,
		Out:            opts.Out,
		Runner:         opts.Runner,
	})
	if err != nil {
		return nil, err
	}
	if len(pre.Problems) > 0 {
		return nil, formatProblems(pre.Problems)
	}
	inv := pre.Inventory
	fmt.Fprintf(opts.Out, "==> Preflight passed: bright (mode=%s, target=%s@%s, %d vCPU, %d MiB RAM)\n",
		pre.Mode, pre.ConnectUser, pre.ConnectHost, pre.Remote.CPUs, pre.Remote.MemoryMB)

	result := &InstallResult{Server: ServerBright, Mode: pre.Mode, TailnetIP: inv.String("bright_tailnet_ip")}

	// For --restore, inspect the latest snapshot (if local restic/docker/podman available) and require explicit confirmation.
	if pre.Mode == ModeRestore {
		snap, err := ConfirmRestore(ctx, opts, pre.Secrets)
		if err != nil {
			return nil, err
		}
		result.RestoreSnapID = snap.ID
	}

	// Resolve and verify signed Bright images when factory is enabled.
	if inv.Bool("bright_factory_enabled") && !opts.SkipImageResolve {
		imgRes, err := ResolveAndVerifyImages(ctx, ResolveImagesOptions{
			Inventory:      inv,
			RevFlag:        opts.RevFlag,
			AllowDowngrade: opts.AllowDowngrade,
			RepoDir:        opts.RepoDir,
			Out:            opts.Out,
			Runner:         opts.Runner,
		})
		if err != nil {
			return nil, err
		}
		result.ImageRevision = imgRes.Revision
	} else if inv.Bool("bright_factory_enabled") {
		if !inv.HasValidDigests() {
			return nil, errors.New("--skip-image-resolve requires valid bright_image_revision and all 6 bright_image_digests in inventory.yml")
		}
		result.ImageRevision = inv.String("bright_image_revision")
	}

	playbookDir := filepath.Join(opts.RepoDir, "nodes", "bright", "ansible")
	sshCommonArgs := ""
	if pre.KnownHostsPath != "" {
		sshCommonArgs = "-o UserKnownHostsFile=" + pre.KnownHostsPath
	}

	if pre.Mode == ModeUpdate {
		// Already converged host: run the full playbook over the tailnet as ops.
		extra := cloneMap(pre.Secrets)
		extra["ansible_host"] = pre.ConnectHost
		extra["ansible_user"] = pre.ConnectUser
		if sshCommonArgs != "" {
			extra["ansible_ssh_common_args"] = sshCommonArgs
		}
		if opts.SSHKeyPath != "" {
			extra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
		}
		fmt.Fprintf(opts.Out, "==> Converging bright over %s@%s...\n", pre.ConnectUser, pre.ConnectHost)
		if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, extra, nil, opts.Out); err != nil {
			return nil, fmt.Errorf("bright playbook failed: %w", err)
		}
	} else {
		// Phase 1a: converge host, Headscale, bright join, and platform services with lockdown deferred.
		extra := cloneMap(pre.Secrets)
		extra["ansible_host"] = pre.ConnectHost
		extra["ansible_user"] = pre.ConnectUser
		extra["bright_defer_lockdown"] = true
		if pre.Mode == ModeNew {
			extra["headscale_allow_empty"] = true
		} else if pre.Mode == ModeRestore {
			extra["bright_restore"] = true
			if result.RestoreSnapID != "" {
				extra["bright_restore_snapshot"] = result.RestoreSnapID
			}
		}
		if sshCommonArgs != "" {
			extra["ansible_ssh_common_args"] = sshCommonArgs
		}
		if opts.SSHKeyPath != "" {
			extra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
		}
		fmt.Fprintf(opts.Out, "==> Running bright phase 1a (Headscale + platform, public SSH still open)...\n")
		if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, extra, nil, opts.Out); err != nil {
			return nil, fmt.Errorf("bright phase 1a failed: %w", err)
		}

		// After base role runs, root login is disabled; use ops on the public address.
		pubIP := inv.String("bright_public_ip")
		if pubIP == "" {
			pubIP = pre.ConnectHost
		}
		brightTS := inv.String("bright_tailnet_ip")

		// Enroll this workstation into the new Headscale (handles old network with the same server name!).
		fmt.Fprintf(opts.Out, "==> Ensuring workstation is enrolled on %s...\n", inv.HeadscaleURL())
		if err := EnsureWorkstationEnrolled(ctx, WorkstationEnrollOptions{
			HeadscaleURL:   inv.HeadscaleURL(),
			BrightSSHHost:  pubIP,
			BrightSSHUser:  DefaultSSHUser,
			BrightTSIP:     brightTS,
			KnownHostsPath: pre.KnownHostsPath,
			SSHKeyPath:     opts.SSHKeyPath,
			NonInteractive: opts.NonInteractive,
			In:             opts.In,
			Out:            opts.Out,
			Runner:         opts.Runner,
		}); err != nil {
			return nil, fmt.Errorf("enroll workstation: %w", err)
		}

		// Pin the tailnet address with the exact already-confirmed host key before locking down SSH.
		if err := PinAliasWithSameKey(pre.KnownHostsPath, pre.ConnectHost, brightTS); err != nil {
			return nil, fmt.Errorf("pin bright tailnet host key: %w", err)
		}

		// Phase 1b: lock down public SSH ONLY after proving SSH over the tailnet (with 3-min auto-revert).
		if !pre.OverTailnet {
			fmt.Fprintf(opts.Out, "==> Proving tailnet SSH and closing public SSH...\n")
			lockExtra := cloneMap(pre.Secrets)
			lockExtra["ansible_host"] = pubIP
			lockExtra["ansible_user"] = DefaultSSHUser
			if sshCommonArgs != "" {
				lockExtra["ansible_ssh_common_args"] = sshCommonArgs
			}
			if opts.SSHKeyPath != "" {
				lockExtra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
			}
			if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, lockExtra, []string{"--tags", "lockdown"}, opts.Out); err != nil {
				return nil, fmt.Errorf("ssh lockdown failed (public SSH remains open or reverts in 3m): %w", err)
			}
		}

		// Phase 2 + watchdog over the tailnet as ops.
		if inv.Bool("bright_factory_enabled") || inv.Bool("bright_watchdog_enabled") {
			fmt.Fprintf(opts.Out, "==> Running bright phase 2 (factory + watchdog) over %s@%s...\n", DefaultSSHUser, brightTS)
			p2Extra := cloneMap(pre.Secrets)
			p2Extra["ansible_host"] = brightTS
			p2Extra["ansible_user"] = DefaultSSHUser
			if sshCommonArgs != "" {
				p2Extra["ansible_ssh_common_args"] = sshCommonArgs
			}
			if opts.SSHKeyPath != "" {
				p2Extra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
			}
			if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, p2Extra, []string{"--tags", "factory,watchdog"}, opts.Out); err != nil {
				return nil, fmt.Errorf("bright phase 2 failed: %w", err)
			}
		}
	}

	// Automatic verification matching the runbook table.
	fmt.Fprintf(opts.Out, "==> Running verification checks...\n")
	checks, verifyErr := VerifyBright(ctx, VerifyOptions{
		Inventory:       inv,
		KnownHostsPath:  pre.KnownHostsPath,
		SSHKeyPath:      opts.SSHKeyPath,
		SkipBackupCheck: opts.SkipBackupCheck,
		Runner:          opts.Runner,
		Out:             opts.Out,
	})
	result.Checks = checks
	result.Duration = time.Since(start)
	result.ManualSteps = BrightManualSteps(inv)

	if verifyErr != nil {
		return result, verifyErr
	}
	return result, nil
}

// InstallHandover runs preflight, retires any old handover node on bright, creates a single-use tailnet key,
// runs the handover playbook, writes handover_tailnet_ip to bright's inventory, converges bright's records,
// and runs verification.
func InstallHandover(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	start := time.Now()
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}

	pre, err := RunPreflight(ctx, PreflightOptions{
		Server:         ServerHandover,
		ConfigDir:      opts.ConfigDir,
		BrightDir:      opts.BrightDir,
		SkipDNSCheck:   opts.SkipDNSCheck,
		SkipSizeCheck:  opts.SkipSizeCheck,
		AcceptHostKey:  opts.AcceptHostKey,
		KnownHostsPath: opts.KnownHostsPath,
		SSHKeyPath:     opts.SSHKeyPath,
		NonInteractive: opts.NonInteractive,
		In:             opts.In,
		Out:            opts.Out,
		Runner:         opts.Runner,
	})
	if err != nil {
		return nil, err
	}
	if len(pre.Problems) > 0 {
		return nil, formatProblems(pre.Problems)
	}
	inv := pre.Inventory
	brightTS := inv.String("bright_tailnet_ip")
	fmt.Fprintf(opts.Out, "==> Preflight passed: handover (mode=%s, target=%s@%s, %d vCPU, %d MiB RAM)\n",
		pre.Mode, pre.ConnectUser, pre.ConnectHost, pre.Remote.CPUs, pre.Remote.MemoryMB)

	result := &InstallResult{Server: ServerHandover, Mode: pre.Mode}
	extra := cloneMap(pre.Secrets)
	extra["ansible_host"] = pre.ConnectHost
	extra["ansible_user"] = pre.ConnectUser
	if pre.KnownHostsPath != "" {
		extra["ansible_ssh_common_args"] = "-o UserKnownHostsFile=" + pre.KnownHostsPath
	}
	if opts.SSHKeyPath != "" {
		extra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
	}

	// Only retire old node and create a preauth key when the handover is not yet joined.
	if pre.Remote.TailnetIP == "" {
		fmt.Fprintf(opts.Out, "==> Retiring any old handover node and creating single-use tailnet key on bright...\n")
		if err := retireHeadscaleNode(ctx, opts.Runner, pre.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, brightTS, inv.HostName); err != nil {
			return nil, fmt.Errorf("retire old handover node: %w", err)
		}
		key, err := createPreauthKey(ctx, opts.Runner, pre.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, brightTS, "tag:handover", "15m")
		if err != nil {
			return nil, fmt.Errorf("create handover preauth key on bright: %w", err)
		}
		extra["tailscale_authkey"] = key
	}

	playbookDir := filepath.Join(opts.RepoDir, "nodes", "handover", "ansible")
	fmt.Fprintf(opts.Out, "==> Running handover playbook over %s@%s...\n", pre.ConnectUser, pre.ConnectHost)
	if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, extra, nil, opts.Out); err != nil {
		return nil, fmt.Errorf("handover playbook failed: %w", err)
	}

	// Read the tailnet address the handover actually received from bright's Headscale.
	handoverTS, err := findNodeIPv4(ctx, opts.Runner, pre.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, brightTS, inv.HostName)
	if err != nil {
		return nil, fmt.Errorf("discover handover tailnet address: %w", err)
	}
	result.TailnetIP = handoverTS
	fmt.Fprintf(opts.Out, "==> Handover joined tailnet with address %s\n", handoverTS)

	if err := PinAliasWithSameKey(pre.KnownHostsPath, pre.ConnectHost, handoverTS); err != nil {
		return nil, fmt.Errorf("pin handover tailnet host key: %w", err)
	}

	// Update handover_tailnet_ip in bright's inventory.yml and converge bright's Headscale records.
	var brightInv *Inventory
	if opts.BrightDir != "" {
		bInvPath, bEncPath := Paths(opts.BrightDir)
		if bInv, err := LoadInventory(ServerBright, bInvPath); err == nil {
			brightInv = bInv
			prevIP := bInv.String("handover_tailnet_ip")
			if prevIP != handoverTS {
				fmt.Fprintf(opts.Out, "==> Updating handover_tailnet_ip in %s (%s -> %s)...\n", bInvPath, prevIP, handoverTS)
				if err := UpdateInventoryLines(bInvPath, "handover", map[string]string{"handover_tailnet_ip": handoverTS}, nil); err != nil {
					return nil, fmt.Errorf("update bright inventory handover_tailnet_ip: %w", err)
				}
				bInv.Vars["handover_tailnet_ip"] = handoverTS
				if bSec, err := DecryptSecrets(ctx, opts.Runner, bEncPath); err == nil {
					bExtra := cloneMap(bSec)
					bExtra["ansible_host"] = brightTS
					bExtra["ansible_user"] = DefaultSSHUser
					if pre.KnownHostsPath != "" {
						bExtra["ansible_ssh_common_args"] = "-o UserKnownHostsFile=" + pre.KnownHostsPath
					}
					if opts.SSHKeyPath != "" {
						bExtra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
					}
					brightPlaybookDir := filepath.Join(opts.RepoDir, "nodes", "bright", "ansible")
					fmt.Fprintf(opts.Out, "==> Converging bright Headscale records...\n")
					if err := runPlaybookWithSecrets(ctx, opts.Runner, brightPlaybookDir, bInvPath, bExtra, []string{"--tags", "platform"}, opts.Out); err != nil {
						return nil, fmt.Errorf("converge bright records: %w", err)
					}
					result.HandoverIPSync = true
				} else {
					fmt.Fprintf(opts.Out, "WARNING: could not decrypt %s to converge bright records automatically: %v\n", bEncPath, err)
				}
			}
		}
	}

	fmt.Fprintf(opts.Out, "==> Running verification checks...\n")
	checks, verifyErr := VerifyHandover(ctx, VerifyOptions{
		Inventory:       inv,
		BrightInventory: brightInv,
		HandoverTSIP:    handoverTS,
		KnownHostsPath:  pre.KnownHostsPath,
		SSHKeyPath:      opts.SSHKeyPath,
		SkipBackupCheck: opts.SkipBackupCheck,
		Runner:          opts.Runner,
		Out:             opts.Out,
	})
	result.Checks = checks
	result.Duration = time.Since(start)
	result.ManualSteps = HandoverManualSteps(inv)

	if verifyErr != nil {
		return result, verifyErr
	}
	return result, nil
}

// WorkstationEnrollOptions configures EnsureWorkstationEnrolled.
type WorkstationEnrollOptions struct {
	HeadscaleURL   string
	BrightSSHHost  string
	BrightSSHUser  string
	BrightTSIP     string
	KnownHostsPath string
	SSHKeyPath     string
	NonInteractive bool
	In             io.Reader
	Out            io.Writer
	Runner         CmdRunner
}

type headscaleNode struct {
	ID          int      `json:"id"`
	Name        string   `json:"name"`
	GivenName   string   `json:"given_name"`
	NodeKey     string   `json:"node_key"`
	PublicKey   string   `json:"public_key"`
	IPAddresses []string `json:"ip_addresses"`
	Tags        []string `json:"tags"`
}

func (n headscaleNode) keys() []string {
	var out []string
	if n.NodeKey != "" {
		out = append(out, n.NodeKey)
	}
	if n.PublicKey != "" {
		out = append(out, n.PublicKey)
	}
	return out
}

func (n headscaleNode) displayName() string {
	if n.GivenName != "" {
		return n.GivenName
	}
	return n.Name
}

func (n headscaleNode) ipv4() string {
	for _, ip := range n.IPAddresses {
		if strings.HasPrefix(ip, "100.") {
			return ip
		}
	}
	return ""
}

// EnsureWorkstationEnrolled guarantees the operator's workstation is a member of the target Headscale network.
// It detects the real case where the workstation is still joined to an OLD network with the same server name
// by comparing Self.PublicKey from `tailscale status --json` against the target Headscale's node list.
func EnsureWorkstationEnrolled(ctx context.Context, opts WorkstationEnrollOptions) error {
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}

	nodes, err := listHeadscaleNodes(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, opts.BrightSSHUser, opts.BrightSSHHost)
	if err != nil {
		return err
	}
	backendState, selfKey, err := localTailscaleStatus(ctx, opts.Runner)
	if err == nil && backendState == "Running" && selfKey != "" && nodeListHasKey(nodes, selfKey) {
		fmt.Fprintf(opts.Out, "    Workstation is already enrolled in this Headscale network.\n")
		return nil
	}

	wasOldNetwork := backendState == "Running" && selfKey != ""
	if wasOldNetwork {
		fmt.Fprintf(opts.Out, "    Workstation is joined to a different network (same or different server name); re-enrolling...\n")
	}

	key, err := createPreauthKey(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, opts.BrightSSHUser, opts.BrightSSHHost, "tag:workstation", "10m")
	if err != nil {
		return fmt.Errorf("create workstation preauth key: %w", err)
	}

	// Write the single-use key to a 0600 file in a 0700 temp dir; removed immediately when done.
	// Never pass the key on argv, stdout, stderr or logs.
	tmpDir, err := os.MkdirTemp("", "aitown-tskey-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return err
	}
	keyFile := filepath.Join(tmpDir, "key")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		return err
	}

	prefix, canRun := tailscalePrivilegePrefix(ctx, opts.Runner, opts.NonInteractive)
	if !canRun {
		return fmt.Errorf("tailscale needs sudo to enroll this workstation; run `sudo -v` first and rerun `aitown node install bright`, or run: sudo tailscale logout && sudo tailscale up --login-server=%s --auth-key=file:<key-file> --accept-dns=false", opts.HeadscaleURL)
	}

	if wasOldNetwork {
		// Best-effort: when the new Headscale shares the old server's URL (with a new noise key),
		// tailscale logout often fails trying to reach the old control plane; --force-reauth below resets it.
		logoutArgs := append(append([]string(nil), prefix...), "tailscale", "logout")
		if err := runInteractiveOrCaptured(ctx, opts.Runner, logoutArgs[0], logoutArgs[1:], opts.In, opts.Out, false); err != nil {
			fmt.Fprintf(opts.Out, "    note: tailscale logout returned an error against the old network (continuing with --force-reauth).\n")
		}
	}

	upArgs := append(append([]string(nil), prefix...), "tailscale", "up",
		"--login-server="+opts.HeadscaleURL,
		"--auth-key=file:"+keyFile,
		"--accept-dns=false",
		"--force-reauth",
		"--timeout=60s",
	)
	if err := runInteractiveOrCaptured(ctx, opts.Runner, upArgs[0], upArgs[1:], opts.In, opts.Out, len(prefix) > 0 && !opts.NonInteractive); err != nil {
		return fmt.Errorf("tailscale up failed: %w", err)
	}

	// Verify the workstation now appears in the NEW Headscale's node table.
	for attempt := 0; attempt < 15; attempt++ {
		_, newKey, stErr := localTailscaleStatus(ctx, opts.Runner)
		if stErr == nil && newKey != "" {
			if curNodes, listErr := listHeadscaleNodes(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, opts.BrightSSHUser, opts.BrightSSHHost); listErr == nil {
				if nodeListHasKey(curNodes, newKey) {
					fmt.Fprintf(opts.Out, "    Workstation enrolled and verified in new Headscale.\n")
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("workstation ran tailscale up but did not appear in the new Headscale node list")
}

func tailscalePrivilegePrefix(ctx context.Context, runner CmdRunner, nonInteractive bool) ([]string, bool) {
	if os.Geteuid() == 0 {
		return nil, true
	}
	if _, _, err := runner(ctx, "sudo", []string{"-n", "true"}, nil, nil); err == nil {
		return []string{"sudo", "-n"}, true
	}
	if !nonInteractive {
		return []string{"sudo"}, true
	}
	return nil, false
}

func runInteractiveOrCaptured(ctx context.Context, runner CmdRunner, name string, args []string, in io.Reader, out io.Writer, interactive bool) error {
	if interactive {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdin = in
		cmd.Stdout = out
		cmd.Stderr = out
		return cmd.Run()
	}
	_, stderr, err := runner(ctx, name, args, nil, nil)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

func localTailscaleStatus(ctx context.Context, runner CmdRunner) (backendState, selfPublicKey string, err error) {
	stdout, _, err := runner(ctx, "tailscale", []string{"status", "--json"}, nil, nil)
	if err != nil {
		return "", "", err
	}
	var st struct {
		BackendState string `json:"BackendState"`
		Self         struct {
			PublicKey string `json:"PublicKey"`
		} `json:"Self"`
	}
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		return "", "", err
	}
	return st.BackendState, st.Self.PublicKey, nil
}

func nodeListHasKey(nodes []headscaleNode, key string) bool {
	want := strings.TrimPrefix(strings.TrimSpace(key), "nodekey:")
	if want == "" {
		return false
	}
	for _, n := range nodes {
		for _, k := range n.keys() {
			if strings.TrimPrefix(strings.TrimSpace(k), "nodekey:") == want {
				return true
			}
		}
	}
	return false
}

func listHeadscaleNodes(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host string) ([]headscaleNode, error) {
	args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, "sudo -n docker exec aitown-headscale headscale nodes list -o json")
	stdout, stderr, err := runner(ctx, "ssh", args, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list Headscale nodes on %s: %w (%s)", host, err, strings.TrimSpace(stderr))
	}
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var nodes []headscaleNode
	if err := json.Unmarshal([]byte(trimmed), &nodes); err != nil {
		return nil, fmt.Errorf("parse Headscale nodes JSON: %w", err)
	}
	return nodes, nil
}

func createPreauthKey(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, tag, expiration string) (string, error) {
	script := fmt.Sprintf(`set -euo pipefail
uid=$(sudo -n docker exec aitown-headscale headscale users list -o json | jq -r '.[] | select(.name == "%s") | .id' | head -n1)
if [ -z "$uid" ]; then
  sudo -n docker exec aitown-headscale headscale users create %s >/dev/null
  uid=$(sudo -n docker exec aitown-headscale headscale users list -o json | jq -r '.[] | select(.name == "%s") | .id' | head -n1)
fi
sudo -n docker exec aitown-headscale headscale preauthkeys create --user "$uid" --tags %s --expiration %s | tail -n1`,
		DefaultHeadscaleUser, DefaultHeadscaleUser, DefaultHeadscaleUser, tag, expiration)
	args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, "bash -s")
	stdout, _, err := runner(ctx, "ssh", args, strings.NewReader(script), nil)
	if err != nil {
		// Never include stdout or stderr that could contain key material.
		return "", fmt.Errorf("failed to create Headscale preauth key for %s on %s: %w", tag, host, err)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	key := strings.TrimSpace(lines[len(lines)-1])
	if key == "" {
		return "", errors.New("headscale returned an empty preauth key")
	}
	return key, nil
}

func retireHeadscaleNode(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, nodeName string) error {
	nodes, err := listHeadscaleNodes(ctx, runner, knownHostsPath, keyPath, user, host)
	if err != nil {
		return err
	}
	var toDelete []int
	for _, n := range nodes {
		if n.displayName() == nodeName {
			toDelete = append(toDelete, n.ID)
		}
	}
	if len(toDelete) == 0 {
		return nil
	}
	for _, id := range toDelete {
		args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host,
			fmt.Sprintf("sudo -n docker exec aitown-headscale headscale nodes delete --force -i %d", id))
		if _, stderr, err := runner(ctx, "ssh", args, nil, nil); err != nil {
			return fmt.Errorf("delete old node %d: %w (%s)", id, err, strings.TrimSpace(stderr))
		}
	}
	args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, "sudo -n docker restart aitown-headscale")
	if _, stderr, err := runner(ctx, "ssh", args, nil, nil); err != nil {
		return fmt.Errorf("restart headscale after retiring node: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

func findNodeIPv4(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, nodeName string) (string, error) {
	for attempt := 0; attempt < 15; attempt++ {
		nodes, err := listHeadscaleNodes(ctx, runner, knownHostsPath, keyPath, user, host)
		if err == nil {
			for _, n := range nodes {
				if n.displayName() == nodeName || n.Name == nodeName {
					if ip := n.ipv4(); ip != "" {
						return ip, nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return "", fmt.Errorf("node %q did not appear with a tailnet IPv4 in Headscale", nodeName)
}

// ConfirmRestore queries the latest bright snapshot metadata (never downloading private keys to the workstation)
// and requires explicit confirmation that the old server is off.
func ConfirmRestore(ctx context.Context, opts InstallOptions, secrets map[string]any) (RestoreSnapshot, error) {
	resticEnv := secString(secrets, "bright_restic_env")
	snap, err := queryLatestBrightSnapshot(ctx, opts.Runner, resticEnv)
	if err != nil {
		return RestoreSnapshot{}, fmt.Errorf("query latest restic backup: %w", err)
	}
	fmt.Fprintf(opts.Out, "==> Latest bright backup snapshot:\n")
	fmt.Fprintf(opts.Out, "    ID:   %s\n", snap.ID)
	fmt.Fprintf(opts.Out, "    Date: %s\n", snap.Time.UTC().Format(time.RFC3339))
	fmt.Fprintf(opts.Out, "    Host: %s\n", snap.Hostname)
	fmt.Fprintf(opts.Out, "    WARNING: two copies of the same Headscale state must NEVER run together.\n")

	if opts.ConfirmRestore != "" {
		if opts.ConfirmRestore == snap.ID || opts.ConfirmRestore == snap.ShortID || opts.ConfirmRestore == ServerBright {
			return snap, nil
		}
		return RestoreSnapshot{}, fmt.Errorf("--confirm-restore %q does not match snapshot %s or %q", opts.ConfirmRestore, snap.ShortID, ServerBright)
	}
	if opts.NonInteractive {
		return RestoreSnapshot{}, fmt.Errorf("refusing non-interactive --restore without --confirm-restore %s (confirm the old server is off)", snap.ShortID)
	}
	fmt.Fprintf(opts.Out, "Confirm the old bright server is powered off and type '%s' to restore: ", ServerBright)
	line, err := bufio.NewReader(opts.In).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return RestoreSnapshot{}, err
	}
	if strings.TrimSpace(line) != ServerBright {
		return RestoreSnapshot{}, errors.New("restore cancelled: confirmation did not match 'bright'")
	}
	return snap, nil
}

func queryLatestBrightSnapshot(ctx context.Context, runner CmdRunner, resticEnv string) (RestoreSnapshot, error) {
	if resticEnv == "" {
		return RestoreSnapshot{}, errors.New("bright_restic_env is empty")
	}
	// Write restic env to a 0600 file inside a 0700 temp dir (never in process args).
	tmpDir, err := os.MkdirTemp("", "aitown-restic-*")
	if err != nil {
		return RestoreSnapshot{}, err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return RestoreSnapshot{}, err
	}
	envFile := filepath.Join(tmpDir, "restic.env")
	if err := os.WriteFile(envFile, []byte(resticEnv+"\n"), 0o600); err != nil {
		return RestoreSnapshot{}, err
	}

	var stdout, stderr string
	if _, err := exec.LookPath("restic"); err == nil {
		kv := parseDotenvLines(resticEnv)
		env := append([]string(nil), os.Environ()...)
		for k, v := range kv {
			env = append(env, k+"="+v)
		}
		stdout, stderr, err = runner(ctx, "restic", []string{"snapshots", "--json", "--tag", "bright", "--host", "aitown-bright", "--latest", "1"}, nil, env)
		if err != nil {
			return RestoreSnapshot{}, fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr))
		}
	} else {
		var containerBin string
		if _, err := exec.LookPath("docker"); err == nil {
			containerBin = "docker"
		} else if _, err := exec.LookPath("podman"); err == nil {
			containerBin = "podman"
		} else {
			return RestoreSnapshot{}, errors.New("restic, docker, or podman is required on the workstation to inspect the snapshot before restoring")
		}
		args := []string{
			"run", "--rm",
			"--env-file", envFile,
			"--read-only",
			"--tmpfs", "/cache",
			"-e", "RESTIC_CACHE_DIR=/cache",
			"--cap-drop", "ALL",
			"--security-opt", "no-new-privileges",
			resticImage,
			"snapshots", "--json", "--tag", "bright", "--host", "aitown-bright", "--latest", "1",
		}
		stdout, stderr, err = runner(ctx, containerBin, args, nil, nil)
		if err != nil {
			return RestoreSnapshot{}, fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr))
		}
	}

	var snaps []RestoreSnapshot
	if err := json.Unmarshal([]byte(stdout), &snaps); err != nil {
		return RestoreSnapshot{}, fmt.Errorf("parse restic snapshots JSON: %w", err)
	}
	if len(snaps) == 0 {
		return RestoreSnapshot{}, errors.New("no bright snapshots found in restic repository")
	}
	// Pick the newest snapshot returned.
	best := snaps[0]
	for _, s := range snaps[1:] {
		if s.Time.After(best.Time) {
			best = s
		}
	}
	return best, nil
}

// runPlaybookWithSecrets passes secrets and extra vars to ansible-playbook through a FIFO (named pipe)
// so plaintext secrets never touch disk or appear in process arguments.
func runPlaybookWithSecrets(ctx context.Context, runner CmdRunner, playbookDir, invPath string, extraVars map[string]any, extraArgs []string, out io.Writer) error {
	payload, err := yaml.Marshal(extraVars)
	if err != nil {
		return fmt.Errorf("marshal extra vars: %w", err)
	}
	tmpDir, err := os.MkdirTemp("", "aitown-vars-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return err
	}
	fifo := filepath.Join(tmpDir, "vars.yml")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		return fmt.Errorf("create vars fifo: %w", err)
	}

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		f, openErr := os.OpenFile(fifo, os.O_WRONLY, 0)
		if openErr != nil {
			return
		}
		_, _ = io.Copy(f, bytes.NewReader(payload))
		_ = f.Close()
	}()

	args := []string{"-i", invPath, "playbook.yml", "-e", "@" + fifo}
	args = append(args, extraArgs...)

	cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
	cmd.Dir = playbookDir
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Env = append(os.Environ(), "PYTHONWARNINGS=ignore")
	runErr := cmd.Run()

	// Ensure the FIFO writer never leaks if ansible-playbook exited before opening it.
	select {
	case <-writerDone:
	default:
		if r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
		<-writerDone
	}
	return runErr
}

func cloneMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func formatProblems(probs []Problem) error {
	var b strings.Builder
	fmt.Fprintf(&b, "preflight failed with %d problem(s):\n", len(probs))
	for _, p := range probs {
		fmt.Fprintf(&b, "  - %s\n", p.String())
	}
	return errors.New(strings.TrimSpace(b.String()))
}
