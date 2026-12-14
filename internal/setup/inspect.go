package setup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

// freshConfig returns the config as it is on disk now (actions change it through child processes, so the copy held
// in Env goes stale); it falls back to env.Config when there is no readable file yet.
func freshConfig(env Env) config.Config {
	if env.ConfigPath != "" {
		if c, err := config.Load(env.ConfigPath); err == nil {
			return c
		}
	}
	return env.Config
}

func pick(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

func isPlaceholderHost(h string) bool {
	h = strings.TrimSpace(h)
	return h == "" || strings.Contains(h, "example.")
}

func inspect(ctx context.Context, env Env, st State) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	cfg := freshConfig(env)
	// Without a config file on disk the values above are only the built-in example, not facts about the VPS.
	_, statErr := os.Stat(env.ConfigPath)
	haveCfg := env.ConfigPath != "" && statErr == nil

	var phases []Phase
	var all []Check
	add := func(phase PhaseID, id, title string, ok bool, detail, hint string) {
		s := StatusPending
		if ok {
			s = StatusDone
		}
		c := Check{ID: id, Title: title, Status: s, Detail: detail, Hint: hint}
		all = append(all, c)
		for i := range phases {
			if phases[i].ID == phase {
				phases[i].Checks = append(phases[i].Checks, c)
			}
		}
	}
	summaries := map[PhaseID]string{
		PhaseWorkstation: "Prepare this workstation's SSH and age keys and save the base configuration.",
		PhaseProvider:    "Identify the Hub and Spoke VPS so later steps reach the right machines.",
		PhaseDNS:         "Set the domain and DNS zone, then generate the Terraform inputs from configuration.",
		PhaseHub:         "Trust and prepare the Hub, create its secrets, and bring up the core services.",
		PhaseTailnet:     "Connect the Hub, Spoke and workstation to the private tailnet.",
		PhaseSpoke:       "Prepare the Spoke and install its Kubernetes and GitOps workloads.",
		PhaseSecurity:    "Close public SSH access and check the platform's security invariants.",
	}
	for _, p := range Phases {
		phases = append(phases, Phase{ID: p, Title: p.String(), Summary: summaries[p]})
	}

	trusted := func(role string) bool {
		host := cfg.Hub.Host
		if role == "spoke" {
			host = cfg.Spoke.Host
		}
		return st.TrustedHosts[role] == host && reFingerprint.MatchString(st.FingerprintsTrusted[role])
	}

	// Workstation.
	key := config.ExpandTilde(cfg.SSH.KeyPath)
	_, privErr := os.Stat(key)
	_, pubErr := os.Stat(key + ".pub")
	add(PhaseWorkstation, "ssh.keypair", "SSH key pair", key != "" && privErr == nil && pubErr == nil, key, "create the SSH key pair")
	home, _ := os.UserHomeDir()
	_, ageErr := AgeRecipient(filepath.Join(home, ".config", "sops", "age", "keys.txt"))
	add(PhaseWorkstation, "age.keypair", "Age key pair", ageErr == nil, pick(ageErr == nil, "public recipient found", "no key found"), "create the age key pair")
	add(PhaseWorkstation, "config.valid", "Base configuration", cfg.Domain != "" && cfg.Domain != "example.com" && cfg.SSH.KeyPath != "", pick(cfg.Domain != "example.com", cfg.Domain, "not saved yet"), "save the domain and SSH identity")

	// Provider.
	addrOK := haveCfg && !isPlaceholderHost(cfg.Hub.Host) && !isPlaceholderHost(cfg.Spoke.Host) && cfg.Hub.Host != cfg.Spoke.Host
	add(PhaseProvider, "vps.addresses", "VPS addresses", addrOK, pick(addrOK, strings.TrimSpace(cfg.Hub.Host+" / "+cfg.Spoke.Host), "not set"), "detect them from the provider or enter them")
	if cfg.Provider.Name == "hostinger" {
		add(PhaseProvider, "vps.ids", "Provider VPS ids", cfg.Provider.HubVPSID != "" && cfg.Provider.SpokeVPSID != "", "", "detect the VPS from the provider")
	}

	// DNS.
	dnsOK := cfg.DNS.Provider != "cloudflare" || cfg.DNS.ZoneID != ""
	add(PhaseDNS, "dns.zone", "Domain and DNS zone", cfg.Domain != "" && cfg.Domain != "example.com" && dnsOK, pick(cfg.Domain != "example.com" && dnsOK, cfg.Domain, "not set"), "set the domain and Cloudflare zone id")
	drifted, derr := Drift(env)
	tf, sops := derr == nil, derr == nil
	for _, f := range drifted {
		switch filepath.Base(f.Path) {
		case "terraform.tfvars":
			tf = false
		case ".sops.yaml":
			sops = false
		}
	}
	add(PhaseDNS, "tfvars.generated", "Terraform variables", tf, "generated from config.yaml", "generate the files")

	// Hub.
	add(PhaseHub, "hub.hostkey", "Hub SSH host key", trusted("hub"), "", "confirm the fingerprint from the provider console")
	add(PhaseHub, "spoke.hostkey", "Spoke SSH host key", trusted("spoke"), "", "confirm the fingerprint from the provider console")
	add(PhaseHub, "hub.host-init", "Hub admin account", haveCfg && cfg.Hub.SSHUser != "" && cfg.Hub.SSHUser != "root", cfg.Hub.SSHUser, "initialise the Hub host")
	add(PhaseHub, "sops.generated", "SOPS configuration", sops, ".sops.yaml from your age key", "generate the files")
	hubProfile := false
	if p, err := secrets.FindProfile(env.RepoRoot, "hub-core"); err == nil {
		_, e := os.Stat(p.FilePath)
		hubProfile = e == nil
	}
	add(PhaseHub, "hub.profile", "Hub secrets (hub-core)", hubProfile, "", "create the hub-core secrets")
	wave1OK := false
	wave1Detail := "missing wave-1 encrypted profiles"
	if hubProfile {
		if missing, mErr := secrets.MissingProfiles(secrets.PrepareOptions{Repo: env.RepoRoot, Bootstrap: true}); mErr == nil {
			if len(missing) == 0 {
				wave1OK = true
				wave1Detail = "all 12 wave-1 profiles encrypted"
			} else {
				var names []string
				for i, it := range missing {
					if i < 3 {
						names = append(names, it.Profile)
					}
				}
				suffix := ""
				if len(missing) > 3 {
					suffix = ", …"
				}
				wave1Detail = fmt.Sprintf("%d remaining (%s%s)", len(missing), strings.Join(names, ", "), suffix)
			}
		}
	}
	add(PhaseHub, "secrets.wave1", "Wave-1 encrypted secrets", wave1OK, wave1Detail, "run the guided Wave-1 secrets wizard")
	done := func(p PhaseID) bool { return trusted("hub") && trusted("spoke") && st.Completed[p] != "" }
	hubDetail := ""
	if !done(PhaseHub) && st.DeploymentStep != "" {
		hubDetail = "last step: " + st.DeploymentStep
	}
	add(PhaseHub, "hub.up", "Hub running", done(PhaseHub), hubDetail, "bring up the Hub")

	// Tailnet.
	add(PhaseTailnet, "tailnet.hub", "Hub on the tailnet", cfg.Hub.TailscaleIP != "", cfg.Hub.TailscaleIP, "join the Hub to the tailnet")
	add(PhaseTailnet, "tailnet.spoke", "Spoke on the tailnet", cfg.Spoke.TailscaleIP != "", cfg.Spoke.TailscaleIP, "join the Spoke to the tailnet")

	// Spoke.

	add(PhaseSpoke, "spoke.host-init", "Spoke admin account", haveCfg && cfg.Spoke.SSHUser != "" && cfg.Spoke.SSHUser != "root", cfg.Spoke.SSHUser, "initialise the Spoke host")
	wave2Profiles := []string{"hub-hermes-env", "spoke-woodpecker", "spoke-renovate"}
	wave2Done := 0
	for _, name := range wave2Profiles {
		if p, pErr := secrets.FindProfile(env.RepoRoot, name); pErr == nil {
			if _, stErr := os.Stat(p.FilePath); stErr == nil {
				wave2Done++
			}
		}
	}
	wave2Detail := fmt.Sprintf("%d/3 wave-2 profiles encrypted", wave2Done)
	if wave2Done < len(wave2Profiles) {
		wave2Detail = "waiting for Forgejo bootstrap (hub-hermes-env, spoke-woodpecker, spoke-renovate)"
	}
	add(PhaseSpoke, "secrets.wave2", "Wave-2 Forgejo & CI secrets", wave2Done == len(wave2Profiles), wave2Detail, "provision Forgejo bots & Wave-2 secrets")
	spokeDetail := ""
	if done(PhaseHub) && !done(PhaseSpoke) && st.DeploymentStep != "" {
		spokeDetail = "last step: " + st.DeploymentStep
	}
	add(PhaseSpoke, "spoke.up", "Spoke running", done(PhaseSpoke), spokeDetail, "provision the Spoke")

	// Security.
	add(PhaseSecurity, "sec.lockdown", "SSH locked down to the tailnet", done(PhaseSecurity), "", "lock down public SSH")

	// Next = first non-done check in phase order; everything after the first gap is blocked.
	var next *Check
	blocked := false
	for i := range phases {
		for j := range phases[i].Checks {
			c := &phases[i].Checks[j]
			if c.Status != StatusDone {
				if blocked {
					c.Status = StatusBlocked
				}
				if next == nil {
					cp := *c
					next = &cp
				}
				blocked = true
			}
		}
	}
	_ = all
	return Snapshot{Phases: phases, Next: next}, nil
}

// String returns the short human title of a phase.
func (p PhaseID) String() string {
	switch p {
	case PhaseWorkstation:
		return "Workstation"
	case PhaseProvider:
		return "Provider"
	case PhaseDNS:
		return "DNS"
	case PhaseHub:
		return "Hub"
	case PhaseTailnet:
		return "Tailnet"
	case PhaseSpoke:
		return "Spoke"
	case PhaseSecurity:
		return "Security"
	}
	return string(p)
}
