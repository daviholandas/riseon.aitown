package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	// HeadscaleContainer is the Headscale container name in hub/compose.yaml.
	HeadscaleContainer = "aitown-headscale"
	// HeadscaleUser owns every tag in hub/headscale/acl.hujson (tagOwners: "aitown@").
	HeadscaleUser = "aitown"
)

var (
	domainRE     = config.DomainRE
	expirationRE = regexp.MustCompile(`^[1-9][0-9]{0,2}[mh]$`)
	authKeyRE    = regexp.MustCompile(`^[A-Za-z0-9_-]{16,256}$`)
	// tailnetPrefix is Headscale's IPv4 range (hub/headscale/config.yaml.tmpl prefixes.v4).
	_, tailnetPrefix, _ = net.ParseCIDR("100.64.0.0/10")
)

// LocalRunner runs a command on the workstation with stdin and returns its stdout. Test seam.
type LocalRunner func(ctx context.Context, stdin io.Reader, name string, args ...string) (string, error)

// TailnetJoinOptions configures `aitown configure tailnet join`.
type TailnetJoinOptions struct {
	Target     string // hub | spoke | workstation (also the ACL tag: tag:<target>)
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
	Commands  []string `json:"commands"`
	// ConfigUpdated lists the config.yaml keys the CLI wrote after a join (set by the command, not by TailnetJoin).
	ConfigUpdated []string `json:"config_updated,omitempty"`
}

func headscaleCmd(args string) string {
	return "sudo docker exec " + HeadscaleContainer + " headscale " + args
}

func tailscaleUpArgs(loginServer, hostname string) []string {
	args := []string{"tailscale", "up", "--reset", "--login-server=" + loginServer, "--auth-key=file:/dev/stdin"}
	if hostname != "" {
		args = append(args, "--hostname="+hostname)
	}
	return args
}

// TailnetJoin enrolls one node in the Headscale tailnet with a single-use pre-auth key tagged tag:<target>. The key
// is created on the Hub, read by this process and handed to `tailscale up` on stdin (--auth-key=file:/dev/stdin), so
// it never appears in a command line, a shell history or the output. Without the tag the ACL drops all traffic.
func TailnetJoin(ctx context.Context, opts TailnetJoinOptions) (TailnetJoinResult, error) {
	target := strings.TrimSpace(opts.Target)
	if target != "hub" && target != "spoke" && target != "workstation" {
		return TailnetJoinResult{}, fmt.Errorf("invalid target %q (allowed: hub, spoke, workstation)", opts.Target)
	}
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	if !domainRE.MatchString(domain) || domain == "example.com" {
		return TailnetJoinResult{}, fmt.Errorf("set a real domain in config.yaml (got %q): Headscale is https://headscale.<domain>", opts.Domain)
	}
	expiration := strings.TrimSpace(opts.Expiration)
	if expiration == "" {
		expiration = "15m"
	}
	if !expirationRE.MatchString(expiration) {
		return TailnetJoinResult{}, fmt.Errorf("invalid expiration %q (e.g. 15m, 1h)", opts.Expiration)
	}
	tag := "tag:" + target
	loginServer := "https://headscale." + domain
	hostname := target
	if target == "workstation" {
		hostname = "" // keep the machine's own name
	}
	up := strings.Join(tailscaleUpArgs(loginServer, hostname), " ")
	res := TailnetJoinResult{
		Target: target,
		Tag:    tag,
		Commands: []string{
			"hub: " + headscaleCmd("users list --name "+HeadscaleUser+" -o json") + " (create the user when absent)",
			"hub: " + headscaleCmd("preauthkeys create --user <id> --tags "+tag+" --expiration "+expiration+" -o json"),
			target + ": sudo " + up + " (key on stdin)",
		},
	}
	if opts.DryRun {
		res.Status = "planned"
		return res, nil
	}
	if opts.SSH == nil {
		return res, fmt.Errorf("ssh client is required")
	}

	userID, err := ensureHeadscaleUser(ctx, opts.SSH)
	if err != nil {
		return res, err
	}
	out, err := opts.SSH.Run(ctx, sshx.TargetHub, headscaleCmd(fmt.Sprintf("preauthkeys create --user %d --tags %s --expiration %s -o json", userID, tag, expiration)))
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

	var joinOut string
	switch target {
	case "hub", "spoke":
		joinOut, err = opts.SSH.RunWithInput(ctx, sshx.Target(target), key, "sudo "+up+" && tailscale ip -4")
		if err != nil {
			return res, fmt.Errorf("tailscale up on %s: %w", target, err)
		}
	case "workstation":
		run := opts.RunLocal
		if run == nil {
			run = defaultLocalRunner
		}
		if _, err = run(ctx, key, "sudo", tailscaleUpArgs(loginServer, "")...); err != nil {
			return res, fmt.Errorf("tailscale up on the workstation: %w", err)
		}
		if joinOut, err = run(ctx, nil, "tailscale", "ip", "-4"); err != nil {
			return res, fmt.Errorf("tailscale ip on the workstation: %w", err)
		}
	}
	ip := tailnetIPv4(joinOut)
	if ip == "" {
		return res, fmt.Errorf("%s joined but reported no tailnet IPv4 in 100.64.0.0/10 (check `tailscale status`)", target)
	}
	res.TailnetIP = ip
	res.Status = "joined"
	return res, nil
}

// ensureHeadscaleUser returns the id of the ACL tag owner, creating the user on first use.
func ensureHeadscaleUser(ctx context.Context, ssh *sshx.Client) (uint64, error) {
	out, err := ssh.Run(ctx, sshx.TargetHub, headscaleCmd("users list --name "+HeadscaleUser+" -o json"))
	if err != nil {
		return 0, fmt.Errorf("list headscale users (is the %s container running?): %w", HeadscaleContainer, err)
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
	out, err = ssh.Run(ctx, sshx.TargetHub, headscaleCmd("users create "+HeadscaleUser+" -o json"))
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

// tailnetIPv4 returns the last IPv4 of the tailnet range in out (`tailscale ip -4` prints one per line).
func tailnetIPv4(out string) string {
	found := ""
	for _, line := range strings.Split(out, "\n") {
		ip := net.ParseIP(strings.TrimSpace(line))
		if ip != nil && ip.To4() != nil && tailnetPrefix.Contains(ip) {
			found = ip.String()
		}
	}
	return found
}

func defaultLocalRunner(ctx context.Context, stdin io.Reader, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdin = stdin
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr // sudo prompts on the terminal
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return out.String(), nil
}

// LookupFunc resolves a host name to addresses (net.DefaultResolver.LookupHost in production).
type LookupFunc func(ctx context.Context, host string) ([]string, error)

// TailnetSwitch moves hub.host and spoke.host from their bootstrap addresses to the Headscale names
// (hub.<internal_domain>, spoke.<internal_domain>) once both nodes joined and the workstation can resolve them. It
// changes cfg only when every check passes, and returns the keys it changed. A nil lookup skips the DNS check.
func TailnetSwitch(ctx context.Context, cfg *config.Config, lookup LookupFunc) ([]string, error) {
	internal := strings.ToLower(strings.TrimSpace(cfg.InternalDomain))
	if !domainRE.MatchString(internal) || internal == "example.com" || strings.HasSuffix(internal, ".example.com") {
		return nil, fmt.Errorf("set a real domain first (internal_domain is %q): aitown configure config set domain=<domain> internal_domain=internal.<domain>", cfg.InternalDomain)
	}
	type node struct {
		target string
		host   *config.HostConfig
	}
	nodes := []node{{"hub", &cfg.Hub}, {"spoke", &cfg.Spoke}}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		ip := strings.TrimSpace(n.host.TailscaleIP)
		if ip == "" {
			return nil, fmt.Errorf("%s has no recorded tailnet IPv4: run `aitown configure tailnet join --target %s` first", n.target, n.target)
		}
		names[i] = n.target + "." + internal
		if lookup == nil {
			continue
		}
		addrs, err := lookup(ctx, names[i])
		if err != nil {
			return nil, fmt.Errorf("%s does not resolve from this workstation (%v): run `aitown configure tailnet join --target workstation` and check MagicDNS, or pass --skip-dns-check", names[i], err)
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
