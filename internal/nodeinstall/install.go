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
	"slices"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

const resticImage = "docker.io/restic/restic:0.20.0@sha256:93999df80d4ac6cb148e82d2ef1fe6a81996f17ff535e772723538211b31555a"

// InstallOptions configures InstallBright and InstallHandover.
type InstallOptions struct {
	Server                string
	ConfigDir             string
	BrightDir             string // sibling bright config dir (for handover)
	RepoDir               string
	Restore               bool
	ConfirmRestore        string // snapshot ID or "bright" to confirm old server is off non-interactively
	RevFlag               string // "", "latest", or 40-hex SHA
	AllowDowngrade        bool
	AllowCheckoutMismatch bool
	SkipImageResolve      bool
	SkipDNSCheck          bool
	SkipBackupCheck       bool
	AcceptHostKey         string
	KnownHostsPath        string
	SSHKeyPath            string
	NonInteractive        bool
	In                    io.Reader
	Out                   io.Writer
	Runner                CmdRunner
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
		SkipImageResolve: opts.SkipImageResolve,
		Server:           ServerBright,
		ConfigDir:        opts.ConfigDir,
		Restore:          opts.Restore,
		SkipDNSCheck:     opts.SkipDNSCheck,
		AcceptHostKey:    opts.AcceptHostKey,
		KnownHostsPath:   opts.KnownHostsPath,
		SSHKeyPath:       opts.SSHKeyPath,
		NonInteractive:   opts.NonInteractive,
		In:               opts.In,
		Out:              opts.Out,
		Runner:           opts.Runner,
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

	// Resolve and verify signed Bright images when factory is enabled (before touching the host).
	if inv.Bool("bright_factory_enabled") && !opts.SkipImageResolve {
		imgRes, err := ResolveAndVerifyImages(ctx, ResolveImagesOptions{
			Inventory:             inv,
			Mode:                  pre.Mode,
			RevFlag:               opts.RevFlag,
			AllowDowngrade:        opts.AllowDowngrade,
			AllowCheckoutMismatch: opts.AllowCheckoutMismatch,
			RepoDir:               opts.RepoDir,
			Out:                   opts.Out,
			Runner:                opts.Runner,
		})
		if err != nil {
			return nil, err
		}
		result.ImageRevision = imgRes.Revision
	} else if inv.Bool("bright_factory_enabled") {
		if !inv.HasValidDigests() {
			return nil, errors.New("--skip-image-resolve requires valid bright_image_revision and bright_image_digests for the factory images (and the agent images when bright_agents_enabled is true) in inventory.yml")
		}
		result.ImageRevision = inv.String("bright_image_revision")
	}

	// Keep any snapshot ID already recorded in install-mode instead of overwriting it with an empty value.
	if pre.Mode == ModeRestore && pre.Remote.RestoreSnapshot != "" && result.RestoreSnapID == "" {
		result.RestoreSnapID = pre.Remote.RestoreSnapshot
	}
	// For --restore when Headscale DB does not exist yet, inspect snapshot metadata and confirm old server is off.
	if pre.Mode == ModeRestore && !pre.Remote.HasHeadscaleDB {
		snap, err := ConfirmRestore(ctx, opts, pre.Secrets)
		if err != nil {
			return nil, err
		}
		if result.RestoreSnapID == "" {
			result.RestoreSnapID = snap.ID
		}
	}

	playbookDir := filepath.Join(opts.RepoDir, "nodes", "bright", "ansible")
	sshCommonArgs := ""
	if pre.KnownHostsPath != "" {
		sshCommonArgs = "-o UserKnownHostsFile=" + pre.KnownHostsPath
	}

	baseExtra := func(host, user string) map[string]any {
		extra := cloneMap(pre.Secrets)
		extra["ansible_host"] = host
		extra["ansible_user"] = user
		if sshCommonArgs != "" {
			extra["ansible_ssh_common_args"] = sshCommonArgs
		}
		if opts.SSHKeyPath != "" {
			extra["ansible_ssh_private_key_file"] = opts.SSHKeyPath
		}
		return extra
	}

	brightTS := inv.String("bright_tailnet_ip")

	if pre.Mode == ModeUpdate {
		fmt.Fprintf(opts.Out, "==> Converging bright over %s@%s...\n", pre.ConnectUser, pre.ConnectHost)
		if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, baseExtra(pre.ConnectHost, pre.ConnectUser), nil, opts.Out); err != nil {
			return nil, fmt.Errorf("bright playbook failed: %w", err)
		}
	} else {
		// Record the chosen mode on the server before touching state so an interrupted run resumes in the same mode.
		if err := writeInstallMode(ctx, opts.Runner, pre.KnownHostsPath, opts.SSHKeyPath, pre.ConnectUser, pre.ConnectHost, pre.Mode, result.RestoreSnapID); err != nil {
			return nil, fmt.Errorf("record install mode on %s: %w", pre.ConnectHost, err)
		}

		// Phase 1a is idempotent: run it unless preflight already connected over the tailnet, so an interruption
		// after db.sqlite was created (before bright joined or Caddy started) always finishes cleanly.
		if !pre.OverTailnet {
			extra := baseExtra(pre.ConnectHost, pre.ConnectUser)
			extra["bright_defer_lockdown"] = true
			if pre.Mode == ModeNew {
				extra["headscale_allow_empty"] = true
			} else if pre.Mode == ModeRestore {
				extra["bright_restore"] = true
				if result.RestoreSnapID != "" {
					extra["bright_restore_snapshot"] = result.RestoreSnapID
				}
			}
			fmt.Fprintf(opts.Out, "==> Running bright phase 1a (Headscale + platform, public SSH still open)...\n")
			if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, extra, nil, opts.Out); err != nil {
				return nil, fmt.Errorf("bright phase 1a failed: %w", err)
			}
		} else {
			fmt.Fprintf(opts.Out, "==> Resuming %s installation over tailnet (%s@%s)...\n", pre.Mode, pre.ConnectUser, pre.ConnectHost)
		}

		// Enroll this workstation into the new Headscale as a new profile (preserves preferences and old profile).
		// Use pre.ConnectHost (tailnet address when public SSH is already closed after lockdown).
		fmt.Fprintf(opts.Out, "==> Ensuring workstation is enrolled on %s...\n", inv.HeadscaleURL())
		if err := EnsureWorkstationEnrolled(ctx, WorkstationEnrollOptions{
			HeadscaleURL:   inv.HeadscaleURL(),
			BrightSSHHost:  pre.ConnectHost,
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

		// Single path: run the exact same full playbook over the tailnet as `update` does
		// (proves tailnet SSH, closes public SSH, converges factory + watchdog).
		fmt.Fprintf(opts.Out, "==> Running full bright playbook over %s@%s...\n", DefaultSSHUser, brightTS)
		if err := runPlaybookWithSecrets(ctx, opts.Runner, playbookDir, inv.Path, baseExtra(brightTS, DefaultSSHUser), nil, opts.Out); err != nil {
			return nil, fmt.Errorf("bright full playbook failed: %w", err)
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
	if pre.Mode != ModeUpdate {
		if err := clearInstallMode(ctx, opts.Runner, pre.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, brightTS); err != nil {
			return result, fmt.Errorf("clear install mode marker: %w", err)
		}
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
	// Decide whether to converge from the LIVE records on bright, not just from inventory.
	var brightInv *Inventory
	if opts.BrightDir != "" {
		bInvPath, bEncPath := Paths(opts.BrightDir)
		bInv, err := LoadInventory(ServerBright, bInvPath)
		if err != nil {
			return nil, fmt.Errorf("load bright inventory %s: %w", bInvPath, err)
		}
		brightInv = bInv
		prevIP := bInv.String("handover_tailnet_ip")
		if prevIP != handoverTS {
			fmt.Fprintf(opts.Out, "==> Updating handover_tailnet_ip in %s (%s -> %s)...\n", bInvPath, prevIP, handoverTS)
			if err := UpdateInventoryLines(bInvPath, "handover", map[string]string{"handover_tailnet_ip": handoverTS}, nil); err != nil {
				return nil, fmt.Errorf("update bright inventory handover_tailnet_ip: %w", err)
			}
			bInv.Vars["handover_tailnet_ip"] = handoverTS
		}
		liveCfg, _, _ := opts.Runner(ctx, "ssh", append(sshBaseArgs(pre.KnownHostsPath, opts.SSHKeyPath, true), DefaultSSHUser+"@"+brightTS, "sudo -n cat /opt/aitown/nodes/bright/headscale/config.yaml"), nil, nil)
		if needsBrightConvergence(liveCfg, bInv.String("internal_domain"), handoverTS) {
			bSec, err := DecryptSecrets(ctx, opts.Runner, bEncPath)
			if err != nil {
				return nil, fmt.Errorf("decrypt bright secrets %s to converge Headscale records: %w", bEncPath, err)
			}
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

// isHandover matches by name or by tag. The name in Headscale is the operating system hostname, which the provider
// chooses, so it may differ from the inventory name. Only the single-use key created here gives the tag.
func (n headscaleNode) isHandover(nodeName string) bool {
	return n.displayName() == nodeName || n.Name == nodeName || slices.Contains(n.Tags, "tag:handover")
}

func (n headscaleNode) ipv4() string {
	for _, ip := range n.IPAddresses {
		if strings.HasPrefix(ip, "100.") {
			return ip
		}
	}
	return ""
}

// tailscalePrefs holds the non-default Tailscale preferences carried over onto a new profile.
type tailscalePrefs struct {
	CorpDNS                *bool    `json:"CorpDNS"`
	OperatorUser           string   `json:"OperatorUser"`
	RouteAll               bool     `json:"RouteAll"`
	ShieldsUp              bool     `json:"ShieldsUp"`
	RunSSH                 bool     `json:"RunSSH"`
	NoSNAT                 bool     `json:"NoSNAT"`
	ExitNodeAllowLANAccess bool     `json:"ExitNodeAllowLANAccess"`
	Hostname               string   `json:"Hostname"`
	AdvertiseRoutes        []string `json:"AdvertiseRoutes"`
	NetfilterMode          *int     `json:"NetfilterMode"`
}

func readTailscalePrefs(ctx context.Context, runner CmdRunner, prefix []string) (tailscalePrefs, error) {
	args := append(append([]string(nil), prefix...), "tailscale", "debug", "prefs")
	stdout, stderr, err := runner(ctx, args[0], args[1:], nil, nil)
	if err != nil {
		return tailscalePrefs{}, fmt.Errorf("read current Tailscale preferences: %w (%s)", err, strings.TrimSpace(stderr))
	}
	var p tailscalePrefs
	if err := json.Unmarshal([]byte(stdout), &p); err != nil {
		return tailscalePrefs{}, fmt.Errorf("parse current Tailscale preferences: %w", err)
	}
	return p, nil
}

func currentTailscaleProfileID(ctx context.Context, runner CmdRunner, prefix []string) string {
	args := append(append([]string(nil), prefix...), "tailscale", "switch", "--list", "--json")
	stdout, _, err := runner(ctx, args[0], args[1:], nil, nil)
	if err != nil {
		return ""
	}
	var profiles []struct {
		ID       string `json:"id"`
		Selected bool   `json:"selected"`
	}
	if err := json.Unmarshal([]byte(stdout), &profiles); err != nil {
		return ""
	}
	for _, p := range profiles {
		if p.Selected && p.ID != "" {
			return p.ID
		}
	}
	return ""
}

func buildTailscaleLoginArgs(headscaleURL, keyFile string, prefs tailscalePrefs) []string {
	args := []string{
		"tailscale", "login",
		"--login-server=" + headscaleURL,
		"--auth-key=file:" + keyFile,
		"--timeout=60s",
	}
	acceptDNS := true
	if prefs.CorpDNS != nil {
		acceptDNS = *prefs.CorpDNS
	}
	args = append(args, fmt.Sprintf("--accept-dns=%v", acceptDNS))
	if prefs.OperatorUser != "" {
		args = append(args, "--operator="+prefs.OperatorUser)
	}
	if prefs.RouteAll {
		args = append(args, "--accept-routes=true")
	}
	if prefs.ShieldsUp {
		args = append(args, "--shields-up=true")
	}
	if prefs.RunSSH {
		args = append(args, "--ssh=true")
	}
	if prefs.NoSNAT {
		args = append(args, "--snat-subnet-routes=false")
	}
	if prefs.ExitNodeAllowLANAccess {
		args = append(args, "--exit-node-allow-lan-access=true")
	}
	if prefs.Hostname != "" {
		args = append(args, "--hostname="+prefs.Hostname)
	}
	if len(prefs.AdvertiseRoutes) > 0 {
		args = append(args, "--advertise-routes="+strings.Join(prefs.AdvertiseRoutes, ","))
	}
	if prefs.NetfilterMode != nil {
		switch *prefs.NetfilterMode {
		case 0:
			args = append(args, "--netfilter-mode=off")
		case 1:
			args = append(args, "--netfilter-mode=nodivert")
		}
	}
	return args
}

// EnsureWorkstationEnrolled guarantees the operator's workstation is a member of the target Headscale network.
// It detects an OLD network sharing the same server URL by comparing Self.PublicKey against the target Headscale's
// node list, adds a NEW profile (never logging out of the old one), carries over current Tailscale preferences,
// and switches back to the old profile if enrolment fails.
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

	if backendState == "Running" && selfKey != "" {
		fmt.Fprintf(opts.Out, "    Workstation is joined to a different network; adding a new profile while keeping the old one...\n")
	}

	prefix, canRun := tailscalePrivilegePrefix(ctx, opts.Runner, opts.NonInteractive)
	if !canRun {
		return fmt.Errorf("tailscale needs sudo to enroll this workstation; run `sudo -v` first and rerun `aitown node install bright`, or run: sudo tailscale login --login-server=%s --auth-key=file:<key-file>", opts.HeadscaleURL)
	}

	prefs, err := readTailscalePrefs(ctx, opts.Runner, prefix)
	if err != nil {
		return err
	}
	prevProfileID := currentTailscaleProfileID(ctx, opts.Runner, prefix)
	rollbackProfile := func() {
		if prevProfileID == "" {
			return
		}
		swArgs := append(append([]string(nil), prefix...), "tailscale", "switch", prevProfileID)
		if _, _, err := opts.Runner(ctx, swArgs[0], swArgs[1:], nil, nil); err == nil {
			fmt.Fprintf(opts.Out, "    Switched back to previous Tailscale profile %s.\n", prevProfileID)
		}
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

	loginArgs := append(append([]string(nil), prefix...), buildTailscaleLoginArgs(opts.HeadscaleURL, keyFile, prefs)...)
	if err := runInteractiveOrCaptured(ctx, opts.Runner, loginArgs[0], loginArgs[1:], opts.In, opts.Out, len(prefix) > 0 && !opts.NonInteractive); err != nil {
		rollbackProfile()
		return fmt.Errorf("tailscale login failed: %w", err)
	}

	// Verify the workstation now appears in the NEW Headscale's node table.
	for attempt := 0; attempt < 15; attempt++ {
		_, newKey, stErr := localTailscaleStatus(ctx, opts.Runner)
		if stErr == nil && newKey != "" {
			if curNodes, listErr := listHeadscaleNodes(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, opts.BrightSSHUser, opts.BrightSSHHost); listErr == nil {
				if nodeListHasKey(curNodes, newKey) {
					fmt.Fprintf(opts.Out, "    Workstation enrolled in new Headscale (previous profile kept).\n")
					if prevProfileID != "" {
						fmt.Fprintf(opts.Out, "    note: switch back to the old network anytime with `tailscale switch %s`.\n", prevProfileID)
					}
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			rollbackProfile()
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	rollbackProfile()
	return errors.New("workstation ran tailscale login but did not appear in the new Headscale node list")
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
	listArgs := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, "sudo -n docker exec aitown-headscale headscale users list -o json")
	findUserID := func() (int, error) {
		out, _, err := runner(ctx, "ssh", listArgs, nil, nil)
		if err != nil {
			return 0, fmt.Errorf("list Headscale users on %s: %w", host, err)
		}
		trimmed := strings.TrimSpace(out)
		if trimmed == "" || trimmed == "null" {
			return 0, nil
		}
		var users []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(trimmed), &users); err != nil {
			return 0, fmt.Errorf("parse Headscale users JSON: %w", err)
		}
		for _, u := range users {
			if u.Name == DefaultHeadscaleUser && u.ID > 0 {
				return u.ID, nil
			}
		}
		return 0, nil
	}
	uid, err := findUserID()
	if err != nil {
		return "", err
	}
	if uid == 0 {
		createArgs := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host,
			fmt.Sprintf("sudo -n docker exec aitown-headscale headscale users create %s", DefaultHeadscaleUser))
		if _, _, err := runner(ctx, "ssh", createArgs, nil, nil); err != nil {
			return "", fmt.Errorf("create Headscale user %s on %s: %w", DefaultHeadscaleUser, host, err)
		}
		uid, err = findUserID()
		if err != nil || uid == 0 {
			return "", fmt.Errorf("failed to resolve Headscale user %s ID on %s", DefaultHeadscaleUser, host)
		}
	}
	keyArgs := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host,
		fmt.Sprintf("sudo -n docker exec aitown-headscale headscale preauthkeys create --user %d --tags %s --expiration %s", uid, tag, expiration))
	stdout, _, err := runner(ctx, "ssh", keyArgs, nil, nil)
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

func needsBrightConvergence(liveConfigYAML, internalDomain, handoverTS string) bool {
	if strings.TrimSpace(liveConfigYAML) == "" || internalDomain == "" || handoverTS == "" {
		return true
	}
	var cfg struct {
		DNS struct {
			ExtraRecords []struct {
				Name  string `yaml:"name"`
				Value string `yaml:"value"`
			} `yaml:"extra_records"`
		} `yaml:"dns"`
	}
	if err := yaml.Unmarshal([]byte(liveConfigYAML), &cfg); err != nil {
		return true
	}
	want := "handover." + internalDomain
	for _, rec := range cfg.DNS.ExtraRecords {
		if rec.Name == want && rec.Value == handoverTS {
			return false
		}
	}
	return true
}

func writeInstallMode(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, mode, snapshot string) error {
	content := "mode=" + mode + "\n"
	if snapshot != "" {
		content += "snapshot=" + snapshot + "\n"
	}
	cmd := "sh -c 'if [ \"$(id -u)\" -eq 0 ]; then S=\"\"; else S=\"sudo -n\"; fi; $S install -d -m 0755 /var/lib/aitown && $S sh -c \"umask 077 && cat >/var/lib/aitown/install-mode\"'"
	args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, cmd)
	_, stderr, err := runner(ctx, "ssh", args, strings.NewReader(content), nil)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

func clearInstallMode(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host string) error {
	args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, "sudo -n rm -f /var/lib/aitown/install-mode")
	_, stderr, err := runner(ctx, "ssh", args, nil, nil)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

func retireHeadscaleNode(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, nodeName string) error {
	nodes, err := listHeadscaleNodes(ctx, runner, knownHostsPath, keyPath, user, host)
	if err != nil {
		return err
	}
	var toDelete []int
	for _, n := range nodes {
		if n.isHandover(nodeName) {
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

func findNodeIPv4Once(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, nodeName string) string {
	nodes, err := listHeadscaleNodes(ctx, runner, knownHostsPath, keyPath, user, host)
	if err != nil {
		return ""
	}
	for _, n := range nodes {
		if n.isHandover(nodeName) {
			if ip := n.ipv4(); ip != "" {
				return ip
			}
		}
	}
	return ""
}

func findNodeIPv4(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host, nodeName string) (string, error) {
	for attempt := 0; attempt < 15; attempt++ {
		if ip := findNodeIPv4Once(ctx, runner, knownHostsPath, keyPath, user, host, nodeName); ip != "" {
			return ip, nil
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
	if err := mkfifo(fifo); err != nil {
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
