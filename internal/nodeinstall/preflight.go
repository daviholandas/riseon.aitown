package nodeinstall

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	ModeNew     = "new"
	ModeUpdate  = "update"
	ModeRestore = "restore"
	ModeMigrate = "migrate"
)

// RemoteState is the read-only snapshot gathered from the target host during preflight.
type RemoteState struct {
	OSID            string   `json:"os_id"`
	OSVersion       string   `json:"os_version"`
	Arch            string   `json:"arch"`
	CPUs            int      `json:"cpus"`
	MemoryMB        int      `json:"memory_mb"`
	PublicIPs       []string `json:"public_ips,omitempty"`
	HasHeadscaleDB  bool     `json:"has_headscale_db"`
	HasLockdown     bool     `json:"has_lockdown"`
	HasHandoverDir  bool     `json:"has_handover_dir"`
	HasDocker       bool     `json:"has_docker"`
	TailnetIP       string   `json:"tailnet_ip"`
	InstallMode     string   `json:"install_mode,omitempty"`
	RestoreSnapshot string   `json:"restore_snapshot,omitempty"`
}

// PreflightOptions configures RunPreflight.
type PreflightOptions struct {
	SkipImageResolve bool
	Server           string
	ConfigDir        string
	BrightDir        string // sibling bright config dir (for handover)
	Restore          bool
	SkipDNSCheck     bool
	AcceptHostKey    string // optional out-of-band SHA256:... fingerprint
	KnownHostsPath   string
	SSHKeyPath       string
	NonInteractive   bool
	In               io.Reader
	Out              io.Writer
	Runner           CmdRunner
	LookupHost       func(ctx context.Context, host string) ([]string, error)
}

// PreflightResult holds the validated state needed to proceed with installation.
type PreflightResult struct {
	Server         string
	Mode           string
	Inventory      *Inventory
	Secrets        map[string]any
	ConnectHost    string
	ConnectUser    string
	OverTailnet    bool
	HostKeyFP      string
	KnownHostsPath string
	Remote         RemoteState
	Problems       []Problem
}

func defaultKnownHostsPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ssh", "known_hosts")
}

// RunPreflight checks everything BEFORE touching the remote host and returns all problems at once.
func RunPreflight(ctx context.Context, opts PreflightOptions) (*PreflightResult, error) {
	if err := ValidateServerName(opts.Server); err != nil {
		return nil, err
	}
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}
	if opts.LookupHost == nil {
		opts.LookupHost = net.DefaultResolver.LookupHost
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.KnownHostsPath == "" {
		opts.KnownHostsPath = defaultKnownHostsPath()
	}

	res := &PreflightResult{
		Server:         opts.Server,
		KnownHostsPath: opts.KnownHostsPath,
	}
	add := func(check, msg, fix string) {
		res.Problems = append(res.Problems, Problem{Check: check, Message: msg, Fix: fix})
	}

	// 1. Local tools.
	for _, bin := range []string{"sops", "age-keygen", "ansible-playbook", "ssh", "ssh-keyscan", "tailscale"} {
		if _, err := exec.LookPath(bin); err != nil {
			add("tools."+bin, fmt.Sprintf("required command %q not found in PATH", bin), fmt.Sprintf("install %s (or run inside `mise x`)", bin))
		}
	}

	// 2. Inventory.
	invPath, encPath := Paths(opts.ConfigDir)
	inv, err := LoadInventory(opts.Server, invPath)
	if err != nil {
		add("inventory", fmt.Sprintf("cannot load %s: %v", invPath, err),
			fmt.Sprintf("copy nodes/%s/ansible/inventory.example.yml to %s and fill it in", opts.Server, invPath))
	} else {
		res.Inventory = inv
		res.Problems = append(res.Problems, ValidateInventory(opts.Server, inv)...)
		// Run it: a version manager shim is in PATH even when no version is selected.
		if opts.Server == ServerBright && inv.Bool("bright_factory_enabled") && !opts.SkipImageResolve {
			if _, stderr, err := opts.Runner(ctx, "cosign", []string{"version"}, nil, nil); err != nil {
				add("tools.cosign", fmt.Sprintf("cosign does not run: %v %s", err, strings.TrimSpace(stderr)), "run `mise install` in the repository")
			}
		}
	}

	// 3. SOPS key & encrypted secrets (names only, never values!).
	if _, err := CheckSOPSKeyEnv(); err != nil {
		add("secrets.sops_key", err.Error(), "export SOPS_AGE_KEY_FILE=/path/to/your/age/keys.txt")
	} else if _, err := os.Stat(encPath); err != nil {
		add("secrets.file", fmt.Sprintf("%s is missing or unreadable", encPath), fmt.Sprintf("run `aitown node secrets %s`", opts.Server))
	} else {
		sec, err := DecryptSecrets(ctx, opts.Runner, encPath)
		if err != nil {
			add("secrets.decrypt", fmt.Sprintf("failed to decrypt %s: %v", encPath, err), "check SOPS_AGE_KEY_FILE matches the age recipient of secrets.enc.yml")
		} else {
			res.Secrets = sec
			res.Problems = append(res.Problems, ValidateSecrets(opts.Server, inv, sec)...)
		}
	}

	// 4. --restore is Bright-only.
	if opts.Restore && opts.Server != ServerBright {
		add("mode.restore", "--restore is currently supported for bright only", "run `aitown node install handover` without --restore (handover apps are deployed from the deploy repo)")
	}

	// 5. DNS check for Headscale name.
	if inv != nil && !opts.SkipDNSCheck {
		hsHost := inv.HeadscaleHost()
		if hsHost == "" {
			add("dns.headscale", "Headscale hostname is not configured", "set domain (bright) or headscale_url (handover) in inventory.yml")
		} else {
			addrs, err := opts.LookupHost(ctx, hsHost)
			if err != nil || len(addrs) == 0 {
				add("dns.headscale", fmt.Sprintf("%s does not resolve (%v)", hsHost, err),
					fmt.Sprintf("create a DNS A record pointing %s to the bright server's public IPv4", hsHost))
			} else if opts.Server == ServerBright {
				pubIP := inv.String("bright_public_ip")
				if pubIP != "" && !contains(addrs, pubIP) {
					add("dns.headscale", fmt.Sprintf("%s resolves to %s, expected %s", hsHost, strings.Join(addrs, ", "), pubIP),
						fmt.Sprintf("point the DNS A record for %s to %s and wait for propagation", hsHost, pubIP))
				}
			}
		}
	}

	// 6. For handover, verify bright is reachable over the tailnet, is the right machine, and Headscale is healthy.
	if opts.Server == ServerHandover && inv != nil {
		btip := inv.String("bright_tailnet_ip")
		if btip != "" {
			if opts.BrightDir != "" {
				bInvPath, _ := Paths(opts.BrightDir)
				if bInv, err := LoadInventory(ServerBright, bInvPath); err == nil {
					if bPub := bInv.PublicIP(); bPub != "" {
						st, stErr := inspectRemoteHost(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, btip)
						if stErr != nil || !contains(st.PublicIPs, bPub) {
							add("bright.identity", fmt.Sprintf("host at %s does not match bright_public_ip %s", btip, bPub),
								"ensure this workstation is switched to the new Headscale profile before installing handover")
						}
					}
				}
			}
			sshArgs := sshBaseArgs(opts.KnownHostsPath, opts.SSHKeyPath, true)
			sshArgs = append(sshArgs, DefaultSSHUser+"@"+btip, "sudo -n docker exec aitown-headscale headscale health")
			if _, stderr, err := opts.Runner(ctx, "ssh", sshArgs, nil, nil); err != nil {
				add("bright.headscale", fmt.Sprintf("cannot verify Headscale on bright (%s): %v (%s)", btip, err, strings.TrimSpace(stderr)),
					"install bright first (`aitown node install bright`) and ensure this workstation is enrolled on the tailnet")
			}
		}
	}

	// 7. SSH reachability + host key confirmation + remote inspection.
	if inv != nil {
		host, user, overTailnet, fp, err := probeAndConfirmSSH(ctx, opts, inv)
		if err != nil {
			add("ssh", err.Error(),
				"ensure the server is booted, SSH port 22 is reachable, your SSH key is installed, and confirm the host key fingerprint against the VPS console")
		} else {
			res.ConnectHost = host
			res.ConnectUser = user
			res.OverTailnet = overTailnet
			res.HostKeyFP = fp

			remote, err := inspectRemoteHost(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, user, host)
			if err != nil {
				add("remote.inspect", fmt.Sprintf("failed to inspect %s@%s: %v", user, host, err), "verify SSH sudo access on the target host")
			} else {
				res.Remote = remote
				if remote.Arch != "" && remote.Arch != "x86_64" {
					add("remote.arch", fmt.Sprintf("unsupported architecture %q (expected x86_64)", remote.Arch), "provision an amd64/x86_64 VPS")
				}
				if remote.OSID != "" && (!strings.EqualFold(remote.OSID, "ubuntu") || remote.OSVersion != "26.04") {
					add("remote.os", fmt.Sprintf("unexpected OS %s %s (expected Ubuntu 26.04)", remote.OSID, remote.OSVersion), "reinstall the VPS with Ubuntu 26.04 LTS")
				}
				minCPU := inv.ExpectedCPUs()
				minMem := inv.ExpectedMemoryMB()
				if remote.CPUs > 0 && remote.CPUs < minCPU {
					add("remote.cpus", fmt.Sprintf("server has %d vCPU, expected at least %d for %s", remote.CPUs, minCPU, opts.Server),
						"verify you targeted the right VPS role (or set expected_cpus in inventory.yml for a lab)")
				}
				if remote.MemoryMB > 0 && remote.MemoryMB < minMem {
					add("remote.memory", fmt.Sprintf("server has %d MiB RAM, expected at least %d MiB for %s", remote.MemoryMB, minMem, opts.Server),
						"verify you targeted the right VPS role (or set expected_memory_mb in inventory.yml for a lab)")
				}

				// Mode selection & protection against wiping existing state or switching mid-install.
				if opts.Server == ServerBright {
					switch {
					case remote.InstallMode != "":
						if opts.Restore && remote.InstallMode != ModeRestore {
							add("mode.mismatch", fmt.Sprintf("server has an unfinished %q installation; refusing to switch to --restore", remote.InstallMode),
								"finish the interrupted installation without --restore, or reinstall the VPS from zero")
						} else if !opts.Restore && remote.InstallMode == ModeRestore {
							add("mode.mismatch", "server has an interrupted restore in progress; refusing to start an empty network",
								"rerun `aitown node install bright --restore` to continue the restore")
						} else {
							res.Mode = remote.InstallMode
						}
					case remote.HasHeadscaleDB && opts.Restore:
						add("mode.restore_live", "this bright server already has Headscale state; refusing --restore over a live server",
							"reinstall the VPS from zero before using --restore, or run without --restore to update")
					case remote.HasHeadscaleDB:
						res.Mode = ModeUpdate
					case opts.Restore:
						res.Mode = ModeRestore
					case inv.String("headscale_state_archive") != "":
						res.Mode = ModeMigrate
					default:
						res.Mode = ModeNew
					}
				} else {
					if remote.HasLockdown && remote.TailnetIP != "" {
						res.Mode = ModeUpdate
					} else {
						res.Mode = ModeNew
					}
				}
			}
		}
	}

	return res, nil
}

func sshBaseArgs(knownHostsPath, keyPath string, strict bool) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=8",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
	}
	if strict {
		args = append(args, "-o", "StrictHostKeyChecking=yes")
	} else {
		args = append(args, "-o", "StrictHostKeyChecking=no")
	}
	if knownHostsPath != "" {
		args = append(args, "-o", "UserKnownHostsFile="+knownHostsPath)
	}
	if keyPath != "" {
		args = append(args, "-i", keyPath)
	}
	return args
}

// dialTCP is a test seam for checking TCP/22 reachability.
var dialTCP = func(ctx context.Context, addr string) bool {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func probeAndConfirmSSH(ctx context.Context, opts PreflightOptions, inv *Inventory) (host, user string, overTailnet bool, fp string, err error) {
	type candidate struct {
		host        string
		user        string
		overTailnet bool
	}
	var candidates []candidate

	// Prefer tailnet address when available (already locked down server).
	// For handover, prefer the live node list on bright (which may hold a newer address than inventory.yml
	// when a previous run failed after lockdown and before writing bright's inventory).
	addCandidate := func(host, user string, overTailnet bool) {
		if host == "" {
			return
		}
		for _, existing := range candidates {
			if existing.host == host && existing.user == user {
				return
			}
		}
		candidates = append(candidates, candidate{host: host, user: user, overTailnet: overTailnet})
	}
	if opts.Server == ServerBright {
		if btip := inv.String("bright_tailnet_ip"); btip != "" {
			addCandidate(btip, DefaultSSHUser, true)
		}
	} else {
		if btip := inv.String("bright_tailnet_ip"); btip != "" {
			if liveIP := findNodeIPv4Once(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, DefaultSSHUser, btip, inv.HostName); liveIP != "" {
				addCandidate(liveIP, DefaultSSHUser, true)
			}
		}
		if opts.BrightDir != "" {
			bInvPath, _ := Paths(opts.BrightDir)
			if bInv, err := LoadInventory(ServerBright, bInvPath); err == nil {
				if htip := bInv.String("handover_tailnet_ip"); htip != "" {
					addCandidate(htip, DefaultSSHUser, true)
				}
			}
		}
	}
	pubHost := inv.PublicIP()
	if pubHost == "" {
		pubHost = inv.String("ansible_host")
	}
	if pubHost != "" {
		if addr, err := netip.ParseAddr(pubHost); err == nil && tailnetRange.Contains(addr) {
			addCandidate(pubHost, DefaultSSHUser, true)
		} else {
			addCandidate(pubHost, "root", false)
			addCandidate(pubHost, DefaultSSHUser, false)
		}
	}

	// Pick the first candidate whose TCP port 22 accepts connections.
	var reachable []candidate
	seenHost := map[string]bool{}
	var tcpOK = map[string]bool{}
	for _, c := range candidates {
		if !seenHost[c.host] {
			seenHost[c.host] = true
			if dialTCP(ctx, net.JoinHostPort(c.host, "22")) {
				tcpOK[c.host] = true
			}
		}
		if tcpOK[c.host] {
			reachable = append(reachable, c)
		}
	}
	if len(reachable) == 0 {
		return "", "", false, "", fmt.Errorf("SSH port 22 is not reachable on any candidate address")
	}

	// Confirm host key for each reachable host before authenticating.
	expectedPubIP := inv.PublicIP()
	pubPinnedFP, hasPubPin := readPinnedHostKey(opts.KnownHostsPath, expectedPubIP)
	confirmedHost := map[string]string{}
	for _, c := range reachable {
		if _, ok := confirmedHost[c.host]; ok {
			continue
		}
		scannedFP, pubLine, err := scanHostKey(ctx, opts.Runner, c.host)
		if err != nil {
			continue
		}
		pinnedFP, hasPinned := readPinnedHostKey(opts.KnownHostsPath, c.host)
		if hasPinned && pinnedFP == scannedFP {
			confirmedHost[c.host] = scannedFP
			continue
		}
		// If a tailnet candidate is unpinned or pinned to a different (old) key, but matches the key already
		// confirmed for this server's public address, pin it automatically without prompting.
		if c.overTailnet && hasPubPin && scannedFP == pubPinnedFP {
			if err := replacePinnedHostKey(opts.KnownHostsPath, c.host, pubLine); err != nil {
				return "", "", false, "", err
			}
			fmt.Fprintf(opts.Out, "    note: pinned tailnet host %s (matches confirmed host key of %s).\n", c.host, expectedPubIP)
			confirmedHost[c.host] = scannedFP
			continue
		}
		if opts.AcceptHostKey != "" {
			if opts.AcceptHostKey != scannedFP {
				return "", "", false, "", fmt.Errorf("host %s fingerprint %s does not match --accept-host-key %s", c.host, scannedFP, opts.AcceptHostKey)
			}
			if err := replacePinnedHostKey(opts.KnownHostsPath, c.host, pubLine); err != nil {
				return "", "", false, "", err
			}
			confirmedHost[c.host] = scannedFP
			continue
		}
		if opts.NonInteractive {
			if hasPinned {
				return "", "", false, "", fmt.Errorf("host key for %s CHANGED (pinned %s, scanned %s); verify against console and rerun with --accept-host-key %s", c.host, pinnedFP, scannedFP, scannedFP)
			}
			return "", "", false, "", fmt.Errorf("host key for %s is not trusted yet (%s); verify against console and rerun with --accept-host-key %s", c.host, scannedFP, scannedFP)
		}
		if hasPinned {
			fmt.Fprintf(opts.Out, "WARNING: host key for %s CHANGED (was %s, now %s).\n", c.host, pinnedFP, scannedFP)
		} else {
			fmt.Fprintf(opts.Out, "Host %s is not in %s yet.\n", c.host, opts.KnownHostsPath)
		}
		fmt.Fprintf(opts.Out, "Scanned ed25519 fingerprint: %s\n", scannedFP)
		fmt.Fprintf(opts.Out, "Compare with the VPS console and type 'yes' to trust this host key: ")
		line, err := bufio.NewReader(opts.In).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", "", false, "", err
		}
		if strings.TrimSpace(strings.ToLower(line)) != "yes" {
			return "", "", false, "", fmt.Errorf("host key for %s was not confirmed", c.host)
		}
		if err := replacePinnedHostKey(opts.KnownHostsPath, c.host, pubLine); err != nil {
			return "", "", false, "", err
		}
		confirmedHost[c.host] = scannedFP
	}

	// Authenticate with strict host key checking against known_hosts.
	// A tailnet candidate is accepted ONLY when the machine itself holds the configured public IP,
	// so an old server still running at 100.64.0.1 is never touched during a reinstall.
	for _, c := range reachable {
		cFP, ok := confirmedHost[c.host]
		if !ok {
			continue
		}
		args := append(sshBaseArgs(opts.KnownHostsPath, opts.SSHKeyPath, true), c.user+"@"+c.host, "true")
		if _, _, err := opts.Runner(ctx, "ssh", args, nil, nil); err != nil {
			continue
		}
		if c.overTailnet && expectedPubIP != "" {
			st, stErr := inspectRemoteHost(ctx, opts.Runner, opts.KnownHostsPath, opts.SSHKeyPath, c.user, c.host)
			if stErr != nil {
				fmt.Fprintf(opts.Out, "    note: could not verify public address on tailnet host %s (%v); skipping tailnet candidate.\n", c.host, stErr)
				continue
			}
			if !contains(st.PublicIPs, expectedPubIP) {
				fmt.Fprintf(opts.Out, "    note: another server answers at %s (public address does not match %s); using public address instead.\n", c.host, expectedPubIP)
				continue
			}
		}
		return c.host, c.user, c.overTailnet, cFP, nil
	}
	return "", "", false, "", fmt.Errorf("SSH authentication failed for reachable candidate(s)")
}

func scanHostKey(ctx context.Context, runner CmdRunner, host string) (fingerprint, knownHostsLine string, err error) {
	stdout, stderr, err := runner(ctx, "ssh-keyscan", []string{"-T", "5", "-t", "ed25519", host}, nil, nil)
	if err != nil {
		return "", "", fmt.Errorf("ssh-keyscan %s: %w (%s)", host, err, strings.TrimSpace(stderr))
	}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, _, key, _, _, parseErr := ssh.ParseKnownHosts([]byte(line))
		if parseErr != nil {
			continue
		}
		return ssh.FingerprintSHA256(key), line, nil
	}
	return "", "", fmt.Errorf("no ed25519 host key returned by %s", host)
}

func readPinnedHostKey(knownHostsPath, host string) (string, bool) {
	data, err := os.ReadFile(knownHostsPath)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		_, hosts, key, _, _, err := ssh.ParseKnownHosts([]byte(line))
		if err != nil {
			continue
		}
		for _, h := range hosts {
			if h == host {
				return ssh.FingerprintSHA256(key), true
			}
		}
	}
	return "", false
}

// replacePinnedHostKey atomically removes any existing entry for host and appends the verified line.
func replacePinnedHostKey(knownHostsPath, host, newLine string) error {
	if err := os.MkdirAll(filepath.Dir(knownHostsPath), 0o700); err != nil {
		return err
	}
	var kept []string
	if data, err := os.ReadFile(knownHostsPath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			_, hosts, _, _, _, parseErr := ssh.ParseKnownHosts([]byte(trimmed))
			if parseErr == nil && contains(hosts, host) {
				if len(hosts) == 1 {
					continue
				}
			}
			kept = append(kept, trimmed)
		}
	}
	kept = append(kept, strings.TrimSpace(newLine))
	return atomicWrite0600(knownHostsPath, []byte(strings.Join(kept, "\n")+"\n"))
}

// PinAliasWithSameKey verifies or writes tailnetIP into known_hosts with the exact key already pinned for pubHost.
func PinAliasWithSameKey(knownHostsPath, pubHost, tailnetIP string) error {
	data, err := os.ReadFile(knownHostsPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", knownHostsPath, err)
	}
	var pubKey ssh.PublicKey
	for _, line := range strings.Split(string(data), "\n") {
		_, hosts, key, _, _, parseErr := ssh.ParseKnownHosts([]byte(line))
		if parseErr != nil {
			continue
		}
		if contains(hosts, pubHost) {
			pubKey = key
			break
		}
	}
	if pubKey == nil {
		return fmt.Errorf("no pinned host key found for %s in %s", pubHost, knownHostsPath)
	}
	if existingFP, has := readPinnedHostKey(knownHostsPath, tailnetIP); has && existingFP == ssh.FingerprintSHA256(pubKey) {
		return nil
	}
	newLine := fmt.Sprintf("%s %s", tailnetIP, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pubKey))))
	return replacePinnedHostKey(knownHostsPath, tailnetIP, newLine)
}

func inspectRemoteHost(ctx context.Context, runner CmdRunner, knownHostsPath, keyPath, user, host string) (RemoteState, error) {
	script := `set -e
. /etc/os-release 2>/dev/null || true
echo "OS_ID=${ID:-}"
echo "OS_VERSION=${VERSION_ID:-}"
echo "ARCH=$(uname -m)"
echo "CPUS=$(nproc)"
echo "MEM_MB=$(awk '/^MemTotal:/{print int($2/1024)}' /proc/meminfo)"
echo "PUBLIC_IPS=$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | tr '\n' ' ')"
if [ "$(id -u)" -eq 0 ]; then SUDO=""; else SUDO="sudo -n"; fi
echo "HAS_HEADSCALE_DB=$($SUDO test -f /var/lib/docker/volumes/aitown-bright_headscale-data/_data/db.sqlite && echo 1 || echo 0)"
echo "HAS_LOCKDOWN=$($SUDO grep -q aitown-ssh-tailnet /etc/nftables.conf 2>/dev/null && echo 1 || echo 0)"
echo "HAS_HANDOVER_DIR=$($SUDO test -d /etc/aitown-handover && echo 1 || echo 0)"
echo "HAS_DOCKER=$(command -v docker >/dev/null 2>&1 && echo 1 || echo 0)"
echo "TAILNET_IP=$(tailscale ip -4 2>/dev/null | head -n1 || true)"
if $SUDO test -f /var/lib/aitown/install-mode; then
  echo "INSTALL_MODE=$($SUDO sed -n 's/^mode=//p' /var/lib/aitown/install-mode | head -n1)"
  echo "INSTALL_SNAPSHOT=$($SUDO sed -n 's/^snapshot=//p' /var/lib/aitown/install-mode | head -n1)"
fi`
	args := append(sshBaseArgs(knownHostsPath, keyPath, true), user+"@"+host, "sh -s")
	stdout, stderr, err := runner(ctx, "ssh", args, strings.NewReader(script), nil)
	if err != nil {
		return RemoteState{}, fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr))
	}
	var st RemoteState
	for _, line := range strings.Split(stdout, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "OS_ID":
			st.OSID = v
		case "OS_VERSION":
			st.OSVersion = v
		case "ARCH":
			st.Arch = v
		case "CPUS":
			st.CPUs, _ = strconv.Atoi(v)
		case "MEM_MB":
			st.MemoryMB, _ = strconv.Atoi(v)
		case "PUBLIC_IPS":
			for _, ip := range strings.Fields(v) {
				if addr, err := netip.ParseAddr(ip); err == nil && addr.Is4() && !tailnetRange.Contains(addr) {
					st.PublicIPs = append(st.PublicIPs, ip)
				}
			}
		case "HAS_HEADSCALE_DB":
			st.HasHeadscaleDB = v == "1"
		case "HAS_LOCKDOWN":
			st.HasLockdown = v == "1"
		case "HAS_HANDOVER_DIR":
			st.HasHandoverDir = v == "1"
		case "HAS_DOCKER":
			st.HasDocker = v == "1"
		case "TAILNET_IP":
			st.TailnetIP = v
		case "INSTALL_MODE":
			st.InstallMode = v
		case "INSTALL_SNAPSHOT":
			st.RestoreSnapshot = v
		}
	}
	return st, nil
}

func contains(list []string, item string) bool {
	for _, s := range list {
		if s == item {
			return true
		}
	}
	return false
}
