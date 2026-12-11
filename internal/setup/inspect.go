package setup

import (
	"context"
	"os"
	"path/filepath"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

func inspect(ctx context.Context, env Env, st State) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	cfg := env.Config
	if env.ConfigPath != "" && cfg.Domain == "" {
		var err error
		cfg, err = config.Load(env.ConfigPath)
		if err != nil {
			return Snapshot{}, err
		}
	}
	checks := make([]Check, 0, 7)
	add := func(id, title string, ok bool, detail, hint string) {
		s := StatusPending
		if ok {
			s = StatusDone
		}
		checks = append(checks, Check{ID: id, Title: title, Status: s, Detail: detail, Hint: hint})
	}
	key := config.ExpandTilde(cfg.SSH.KeyPath)
	_, privErr := os.Stat(key)
	_, pubErr := os.Stat(key + ".pub")
	add("ssh.keypair", "SSH key pair", privErr == nil && pubErr == nil, key, "create the configured SSH key pair")
	agePath := filepath.Join(config.ExpandTilde("~/.config/sops/age"), "keys.txt")
	_, ageErr := AgeRecipient(agePath)
	add("age.keypair", "Age public recipient", ageErr == nil, "local age key file", "create an age key pair with a public key comment")
	valid := cfg.Domain != "" && cfg.SSH.KeyPath != ""
	add("config.valid", "Configuration", valid, "config.yaml", "complete config.yaml")
	phases := make([]Phase, 0, len(Phases))
	for _, p := range Phases {
		var items []Check
		switch p {
		case PhaseWorkstation:
			items = checks[:3]
		case PhaseDNS, PhaseHub:
			files, err := Drift(env)
			id := "tfvars.generated"
			title := "Terraform variables"
			if p == PhaseHub {
				id = "sops.generated"
				title = "SOPS age recipient"
			}
			ok := err == nil
			for _, f := range files {
				if (p == PhaseDNS && filepath.Base(f.Path) == "terraform.tfvars") || (p == PhaseHub && filepath.Base(f.Path) == ".sops.yaml") {
					ok = false
				}
			}
			items = []Check{{ID: id, Title: title, Status: StatusDone, Detail: "generated file current"}}
			if !ok {
				items[0].Status = StatusPending
				items[0].Detail = "generated file missing or drifted"
				items[0].Hint = "run aitown setup render --write"
			}
		case PhaseProvider, PhaseTailnet, PhaseSpoke, PhaseSecurity:
			_, done := st.Completed[p]
			status := StatusPending
			if done {
				status = StatusDone
			}
			items = []Check{{ID: string(p) + ".recorded", Title: p.String(), Status: status, Detail: "local progress state", Hint: "complete this phase"}}
		}
		phases = append(phases, Phase{ID: p, Title: p.String(), Checks: items})
	}
	var next *Check
	blocked := false
	for i := range phases {
		for j := range phases[i].Checks {
			c := &phases[i].Checks[j]
			if next == nil && c.Status != StatusDone {
				if blocked {
					c.Status = StatusBlocked
				}
				next = c
			}
			if c.Status != StatusDone {
				blocked = true
			}
		}
	}
	return Snapshot{Phases: phases, Next: next}, nil
}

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
