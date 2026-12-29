package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	// HeadscaleContainer is the Headscale container name in nodes/bright/compose.yaml.
	HeadscaleContainer = "aitown-headscale"
	// HeadscaleUser owns every tag in nodes/bright/headscale/acl.hujson (tagOwners: "aitown@").
	HeadscaleUser = "aitown"
)

var (
	domainRE     = config.DomainRE
	expirationRE = regexp.MustCompile(`^[1-9][0-9]{0,2}[mh]$`)
	authKeyRE    = regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`)
	// tailnetPrefix is Headscale's IPv4 range (nodes/bright/headscale/config.yaml.tmpl prefixes.v4).
	tailnetPrefix = netip.MustParsePrefix("100.64.0.0/10")

	headscaleReadyAttempts = 10
	headscaleReadyInterval = time.Second
)

func isHeadscaleStartingErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{"no such file or directory", "connection refused", "is restarting", "not running"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// LocalRunner runs a command on the workstation with stdin and returns its stdout. Test seam.
type LocalRunner func(ctx context.Context, stdin io.Reader, name string, args ...string) (string, error)

// TailnetJoinOptions configures `aitown provision tailnet join`.
type TailnetJoinOptions struct {
	Target     string // bright | handover | workstation (also the ACL tag: tag:<target>)
	Domain     string // Headscale is https://headscale.<domain>
	Expiration string // pre-auth key lifetime, default 15m
	DryRun     bool
	SSH        *sshx.Client
	RunLocal   LocalRunner
}

// TailnetJoinResult reports one join. The pre-auth key is never part of it.
type TailnetJoinResult struct {
	Target    string   `json:"target"`
	Tag       string   `json:"tag"`
	TailnetIP string   `json:"tailnet_ip,omitempty"`
	Status    string   `json:"status"` // planned | joined
	Reused    bool     `json:"reused,omitempty"`
	Commands  []string `json:"commands"`
	// ConfigUpdated lists the config.yaml keys the CLI wrote after a join (set by the command, not by TailnetJoin).
	ConfigUpdated []string `json:"config_updated,omitempty"`
}

func headscaleCmd(args string) string {
	return "sudo docker exec " + HeadscaleContainer + " headscale " + args
}

func tailscaleUpArgs(loginServer, hostname string) []string {
	args := []string{"tailscale", "up", "--login-server=" + loginServer, "--auth-key=file:/dev/stdin"}
	if hostname != "" {
		args = append(args, "--hostname="+hostname)
	}
	return args
}

func tailnetIdentity(opts TailnetJoinOptions) (string, string, error) {
	target := strings.TrimSpace(opts.Target)
	if target != "bright" && target != "handover" && target != "workstation" {
		return "", "", fmt.Errorf("invalid target %q (allowed: bright, handover, workstation)", opts.Target)
	}
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	if !domainRE.MatchString(domain) || domain == "example.com" {
		return "", "", fmt.Errorf("set a real domain in config.yaml (got %q): Headscale is https://headscale.<domain>", opts.Domain)
	}
	return target, "https://headscale." + domain, nil
}

// CheckTailnetMembership reads the local daemon without issuing credentials or
// changing profiles. Only a client with no existing identity may enroll. A
// stopped, expired, unrelated or otherwise ambiguous profile needs operator review.
func CheckTailnetMembership(ctx context.Context, opts TailnetJoinOptions) (string, error) {
	target, server, err := tailnetIdentity(opts)
	if err != nil {
		return "", err
	}
	read := func(args ...string) (string, error) {
		if target == "workstation" {
			run := opts.RunLocal
			if run == nil {
				run = defaultLocalRunner
			}
			return run(ctx, nil, "tailscale", args...)
		}
		if opts.SSH == nil {
			return "", fmt.Errorf("SSH client required")
		}
		return opts.SSH.Run(ctx, sshx.Target(target), "tailscale "+strings.Join(args, " "))
	}
	// Never include raw preferences, login URLs, peer metadata or stderr in
	// diagnostics. The daemon's ControlURL is authoritative for the current profile.
	var prefs struct{ ControlURL *string }
	p, err := read("debug", "prefs")
	if err != nil || json.Unmarshal([]byte(p), &prefs) != nil || prefs.ControlURL == nil {
		return "", fmt.Errorf("cannot verify %s Tailscale control server; check tailscaled and permissions", target)
	}
	var status struct {
		BackendState   string
		HaveNodeKey    bool
		CurrentTailnet *struct{}
		TailscaleIPs   []netip.Addr
		Self           struct {
			Online bool
			Tags   []string
		}
	}
	raw, err := read("status", "--json", "--peers=false")
	if err != nil || json.Unmarshal([]byte(raw), &status) != nil {
		return "", fmt.Errorf("cannot verify %s Tailscale status", target)
	}
	control := strings.TrimSuffix(*prefs.ControlURL, "/")
	if status.BackendState == "NeedsLogin" && !status.HaveNodeKey && status.CurrentTailnet == nil &&
		!status.Self.Online && len(status.TailscaleIPs) == 0 && len(status.Self.Tags) == 0 {
		switch control {
		case "", "https://controlplane.tailscale.com", "https://login.tailscale.com", server:
			return "", nil
		}
	}
	if control != server {
		return "", fmt.Errorf("%s Tailscale is configured for a different control server; refusing to switch profiles", target)
	}
	if status.BackendState != "Running" || !status.Self.Online {
		return "", fmt.Errorf("%s Tailscale profile is not connected; restore its connection before retrying", target)
	}
	if len(status.Self.Tags) != 1 || status.Self.Tags[0] != "tag:"+target {
		return "", fmt.Errorf("%s Tailscale role tag does not match; review Headscale membership", target)
	}
	var found string
	for _, ip := range status.TailscaleIPs {
		if !ip.Is4() {
			continue
		}
		if found != "" || !tailnetPrefix.Contains(ip) {
			return "", fmt.Errorf("%s has ambiguous or invalid Tailnet IPv4 addresses", target)
		}
		found = ip.String()
	}
	if found == "" {
		return "", fmt.Errorf("%s has no connected Tailnet IPv4 address", target)
	}
	return found, nil
}

// TailnetJoin enrolls one node in the Headscale tailnet with a single-use pre-auth key tagged tag:<target>. The key
// is created on the Bright, read by this process and handed to `tailscale up` on stdin (--auth-key=file:/dev/stdin), so
// it never appears in a command line, a shell history or the output. Without the tag the ACL drops all traffic.
func TailnetJoin(ctx context.Context, opts TailnetJoinOptions) (TailnetJoinResult, error) {
	target, loginServer, err := tailnetIdentity(opts)
	if err != nil {
		return TailnetJoinResult{}, err
	}
	expiration := strings.TrimSpace(opts.Expiration)
	if expiration == "" {
		expiration = "15m"
	}
	if !expirationRE.MatchString(expiration) {
		return TailnetJoinResult{}, fmt.Errorf("invalid expiration %q (e.g. 15m, 1h)", opts.Expiration)
	}
	tag := "tag:" + target
	hostname := target
	if target == "workstation" {
		hostname = "" // keep the machine's own name
	}
	up := strings.Join(tailscaleUpArgs(loginServer, hostname), " ")
	res := TailnetJoinResult{
		Target: target,
		Tag:    tag,
		Commands: []string{
			"bright: " + headscaleCmd("users list --name "+HeadscaleUser+" -o json") + " (create the user when absent)",
			"bright: " + headscaleCmd("preauthkeys create --user <id> --tags "+tag+" --expiration "+expiration+" -o json"),
			target + ": sudo -n " + up + " (key on stdin)",
		},
	}
	if opts.DryRun {
		res.Status = "planned"
		return res, nil
	}
	ip, err := CheckTailnetMembership(ctx, opts)
	if err != nil {
		return res, err
	}
	if ip != "" {
		res.TailnetIP = ip
		res.Status = "joined"
		res.Reused = true
		res.Commands = []string{target + ": tailscale debug prefs", target + ": tailscale status --json --peers=false"}
		return res, nil
	}
	if opts.SSH == nil {
		return res, fmt.Errorf("ssh client is required")
	}

	userID, err := ensureHeadscaleUser(ctx, opts.SSH)
	if err != nil {
		return res, err
	}
	out, err := opts.SSH.Run(ctx, sshx.TargetBright, headscaleCmd(fmt.Sprintf("preauthkeys create --user %d --tags %s --expiration %s -o json", userID, tag, expiration)))
	if err != nil {
		return res, fmt.Errorf("create pre-auth key: %w", err)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &created); err != nil || !authKeyRE.MatchString(created.Key) {
		return res, fmt.Errorf("headscale did not return a pre-auth key (unexpected output format)")
	}
	key := strings.NewReader(created.Key)

	switch target {
	case "bright", "handover":
		_, err = opts.SSH.RunWithInput(ctx, sshx.Target(target), key, "sudo -n "+up)
	case "workstation":
		run := opts.RunLocal
		if run == nil {
			run = defaultLocalRunner
		}
		_, err = run(ctx, key, "sudo", append([]string{"-n"}, tailscaleUpArgs(loginServer, "")...)...)
	}
	if err != nil {
		return res, fmt.Errorf("tailscale up failed on %s; check non-interactive sudo permissions and Headscale availability", target)
	}
	ip, err = CheckTailnetMembership(ctx, opts)
	if err != nil {
		return res, err
	}
	if ip == "" {
		return res, fmt.Errorf("%s Tailnet enrollment was not confirmed", target)
	}
	res.TailnetIP = ip
	res.Status = "joined"
	return res, nil
}

// ensureHeadscaleUser returns the id of the ACL tag owner, creating the user on first use.
func ensureHeadscaleUser(ctx context.Context, ssh *sshx.Client) (uint64, error) {
	var out string
	var err error
	for attempt := 0; attempt < headscaleReadyAttempts; attempt++ {
		out, err = ssh.Run(ctx, sshx.TargetBright, headscaleCmd("users list --name "+HeadscaleUser+" -o json"))
		if err == nil {
			break
		}
		if !isHeadscaleStartingErr(err) || attempt+1 >= headscaleReadyAttempts {
			return 0, fmt.Errorf("list headscale users (is the %s container running?): %w", HeadscaleContainer, err)
		}
		if headscaleReadyInterval > 0 {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(headscaleReadyInterval):
			}
		}
	}
	var users []map[string]any
	if trimmed := strings.TrimSpace(out); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal([]byte(trimmed), &users); err != nil {
			return 0, fmt.Errorf("parse headscale users: %w", err)
		}
	}
	for _, u := range users {
		if u["name"] == HeadscaleUser {
			return headscaleID(u["id"])
		}
	}
	out, err = ssh.Run(ctx, sshx.TargetBright, headscaleCmd("users create "+HeadscaleUser+" -o json"))
	if err != nil {
		return 0, fmt.Errorf("create headscale user %s: %w", HeadscaleUser, err)
	}
	var created map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &created); err != nil {
		return 0, fmt.Errorf("parse created headscale user: %w", err)
	}
	return headscaleID(created["id"])
}

// headscaleID accepts the numeric id Headscale prints (`"id": 1`) and the string form protobuf JSON may use.
func headscaleID(v any) (uint64, error) {
	switch id := v.(type) {
	case float64:
		if id >= 1 && id == float64(uint64(id)) {
			return uint64(id), nil
		}
	case string:
		if n, err := strconv.ParseUint(id, 10, 64); err == nil && n >= 1 {
			return n, nil
		}
	}
	return 0, fmt.Errorf("unexpected headscale user id %v", v)
}

func defaultLocalRunner(ctx context.Context, stdin io.Reader, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdin = stdin
	cmd.Stdout = &out
	// Child diagnostics may contain profile details or an authentication URL.
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return out.String(), nil
}

// LookupFunc resolves a host name to addresses (net.DefaultResolver.LookupHost in production).
type LookupFunc func(ctx context.Context, host string) ([]string, error)

// TailnetSwitch moves bright.host and handover.host from their bootstrap addresses to the Headscale names
// (bright.<internal_domain>, handover.<internal_domain>) once both nodes joined and the workstation can resolve them. It
// changes cfg only when every check passes, and returns the keys it changed. A nil lookup skips the DNS check.
func TailnetSwitch(ctx context.Context, cfg *config.Config, lookup LookupFunc) ([]string, error) {
	internal := strings.ToLower(strings.TrimSpace(cfg.InternalDomain))
	if !domainRE.MatchString(internal) || internal == "example.com" || strings.HasSuffix(internal, ".example.com") {
		return nil, fmt.Errorf("set a real domain first (internal_domain is %q): aitown provision config set domain=<domain> internal_domain=internal.<domain>", cfg.InternalDomain)
	}
	type node struct {
		target string
		host   *config.HostConfig
	}
	nodes := []node{{"bright", &cfg.Bright}, {"handover", &cfg.Handover}}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		ip := strings.TrimSpace(n.host.TailscaleIP)
		if ip == "" {
			return nil, fmt.Errorf("%s has no recorded tailnet IPv4: run `aitown provision tailnet join --target %s` first", n.target, n.target)
		}
		names[i] = n.target + "." + internal
		if lookup == nil {
			continue
		}
		addrs, err := lookup(ctx, names[i])
		if err != nil {
			return nil, fmt.Errorf("%s does not resolve from this workstation (%v): run `aitown provision tailnet join --target workstation` and check MagicDNS, or pass --skip-dns-check", names[i], err)
		}
		matched := false
		for _, a := range addrs {
			matched = matched || a == ip
		}
		if !matched {
			return nil, fmt.Errorf("%s resolves to %s, not the %s tailnet IPv4 %s: check `tailscale status` before switching", names[i], strings.Join(addrs, ","), n.target, ip)
		}
	}
	var changed []string
	for i, n := range nodes {
		if n.host.Host != names[i] {
			n.host.Host = names[i]
			changed = append(changed, n.target+".host")
		}
	}
	return changed, nil
}
