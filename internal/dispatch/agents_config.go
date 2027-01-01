package dispatch

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The CLIs a role can use. Hermes is the old runner; the others are runs of the agent runtime
// (docs/v2/agent-runtime.md).
const (
	cliHermes = "hermes"
	cliClaude = "claude"
	cliCodex  = "codex"
	cliOMP    = "omp"
	cliAGY    = "agy"

	roleHousekeeper = "housekeeper"
	maxAgentEntries = 4
)

var runtimeCLIs = []string{cliClaude, cliCodex, cliOMP, cliAGY}

var agentRoles = []string{"lead", "engineer", "reviewer", roleHousekeeper}

var agentRoleStage = map[string]string{"lead": "refining", "engineer": "in-progress", "reviewer": "review"}

// AgentEntry is one choice of a role: which CLI does the work, with which provider and model. An empty model
// means the default of the CLI.
type AgentEntry struct {
	CLI      string `json:"cli"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// defaultAgentEntries is what a role uses when the owner chose nothing. factory/config/roles.yaml has the same
// lists; TestAgentDefaultsMatchFactory keeps them equal.
var defaultAgentEntries = map[string][]AgentEntry{
	"lead": {
		{cliHermes, "zai", "glm-5.4"},
		{cliHermes, "minimax", "MiniMax-M4"},
	},
	"engineer": {
		{cliClaude, "anthropic", "claude-sonnet-5-6"},
		{cliCodex, "openai", "gpt-6.2-sol"},
		{cliOMP, "zai", "zai/glm-5.4"},
	},
	"reviewer": {
		{cliAGY, "google", ""},
		{cliOMP, "zai", "zai/glm-5.4"},
		{cliCodex, "openai", "gpt-6.2-sol"},
	},
	roleHousekeeper: {
		{cliOMP, "zai", "zai/glm-5.4"},
		{cliCodex, "openai", "gpt-6.2-sol"},
	},
}

// allowedAgentProviders says which providers a CLI can use for a role.
func allowedAgentProviders(role, cli string) []string {
	switch cli {
	case cliClaude:
		return []string{"anthropic"}
	case cliCodex:
		return []string{"openai"}
	case cliAGY:
		return []string{"google"}
	case cliOMP:
		return []string{"zai", "minimax", "kilo"}
	case cliHermes:
		// Hermes has no Claude login since ADR-0016, and it does not take the Housekeeper.
		switch role {
		case "lead":
			return []string{"zai", "minimax", "openai-codex"}
		case "engineer":
			return []string{"minimax", "openai-codex"}
		case "reviewer":
			return []string{"zai", "kilo"}
		}
	}
	return nil
}

func cliLabel(cli string) string {
	switch cli {
	case cliHermes:
		return "Hermes"
	case cliClaude:
		return "Claude Code"
	case cliCodex:
		return "Codex"
	case cliOMP:
		return "omp"
	case cliAGY:
		return "agy"
	}
	return cli
}

func agentRoleLabel(role string) string {
	switch role {
	case "lead":
		return "Lead"
	case "engineer":
		return "Engineer"
	case "reviewer":
		return "Reviewer"
	case roleHousekeeper:
		return "Housekeeper"
	}
	return role
}

// label names an entry for the owner: "omp (zai/glm-5.4)", "Hermes (Z.AI, glm-5.4)".
func (e AgentEntry) label() string {
	detail := e.Model
	if e.CLI == cliHermes {
		provider := providerLabel(e.Provider)
		if provider == "" {
			provider = e.Provider
		}
		detail = strings.TrimSuffix(provider+", "+e.Model, ", ")
	}
	if detail == "" {
		return cliLabel(e.CLI)
	}
	return cliLabel(e.CLI) + " (" + detail + ")"
}

func validateAgentEntry(role string, e AgentEntry) error {
	if e.CLI != cliHermes && !slices.Contains(runtimeCLIs, e.CLI) {
		return errors.New("CLI desconhecida. Use hermes, claude, codex, omp ou agy.")
	}
	allowed := allowedAgentProviders(role, e.CLI)
	if len(allowed) == 0 {
		return fmt.Errorf("A CLI %s não atende o papel %s.", cliLabel(e.CLI), agentRoleLabel(role))
	}
	if !slices.Contains(allowed, e.Provider) {
		return fmt.Errorf("Com %s, o papel %s aceita só os provedores: %s.", cliLabel(e.CLI), agentRoleLabel(role), strings.Join(allowed, ", "))
	}
	if e.Model == "" {
		if e.CLI == cliHermes || e.CLI == cliOMP {
			return fmt.Errorf("Informe o modelo para %s.", cliLabel(e.CLI))
		}
		return nil
	}
	if !publishedModel.MatchString(e.Model) {
		return errors.New("Identificador de modelo inválido. Use apenas letras, números e . _ : / - (máximo de 96 caracteres).")
	}
	model := strings.ToLower(e.Model)
	if e.CLI == cliOMP {
		// omp names a model as provider/model.
		rest, ok := strings.CutPrefix(model, e.Provider+"/")
		if !ok || rest == "" {
			return fmt.Errorf("No omp, o modelo precisa começar com %q.", e.Provider+"/")
		}
		model = rest
	}
	switch e.Provider {
	case "zai":
		if !strings.HasPrefix(model, "glm-") {
			return errors.New("Para Z.AI, o identificador do modelo precisa começar com \"glm-\".")
		}
	case "kilo":
		owner, name, ok := strings.Cut(model, "/")
		if !ok || name == "" || !slices.Contains(kiloAllowedOwners, owner) {
			return fmt.Errorf("O modelo %q não está na lista permitida do Kilo. Use o formato dono/modelo com um destes donos: %s.", e.Model, strings.Join(kiloAllowedOwners, ", "))
		}
	}
	return nil
}

// ValidateAgentChain checks the ordered choices of a role. Errors are safe pt-BR text for the dashboard.
func ValidateAgentChain(role string, entries []AgentEntry) error {
	if !slices.Contains(agentRoles, role) {
		return errors.New("Papel inválido.")
	}
	if len(entries) < 1 || len(entries) > maxAgentEntries {
		return fmt.Errorf("Escolha entre 1 e %d opções.", maxAgentEntries)
	}
	seen := map[AgentEntry]bool{}
	for _, e := range entries {
		if err := validateAgentEntry(role, e); err != nil {
			return err
		}
		same := AgentEntry{e.CLI, e.Provider, strings.ToLower(e.Model)}
		if seen[same] {
			return errors.New("Não repita a mesma CLI, provedor e modelo na lista.")
		}
		seen[same] = true
	}
	return nil
}

// vendorAliases joins the names one company appears under in configurations, receipts and model identifiers.
var vendorAliases = map[string]string{
	"anthropic": "anthropic", "claude-subscription-directsdk": "anthropic", "claude-subscription-directsdk-experimental": "anthropic", "claude": "anthropic",
	"openai": "openai", "openai-codex": "openai", "codex": "openai", "chatgpt": "openai",
	"google": "google", "gemini": "google", "google-antigravity": "google", "antigravity": "google", "agy": "google", "vertex": "google",
	"zai": "zai", "z-ai": "zai", "zhipu": "zai",
}

var modelVendors = []struct{ prefix, vendor string }{
	{"claude", "anthropic"}, {"gpt-", "openai"}, {"o1", "openai"}, {"o3", "openai"}, {"o4", "openai"},
	{"gemini", "google"}, {"gemma", "google"}, {"glm-", "zai"}, {"minimax", "minimax"},
	{"mimo", "xiaomi"}, {"qwen", "qwen"}, {"kimi", "moonshotai"}, {"deepseek", "deepseek"},
}

func vendorName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if v := vendorAliases[name]; v != "" {
		return v
	}
	return name
}

// vendors lists every company behind a provider and model pair. It is deliberately wide: a gateway counts as
// one, and so does the maker of the model it serves, so the Reviewer never shares either with an author.
func vendors(provider, model string) []string {
	var out []string
	add := func(v string) {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	add(vendorName(provider))
	parts := strings.Split(strings.ToLower(model), "/")
	for _, part := range parts[:len(parts)-1] {
		add(vendorName(part))
	}
	name := parts[len(parts)-1]
	for _, m := range modelVendors {
		if strings.HasPrefix(name, m.prefix) {
			add(m.vendor)
		}
	}
	return out
}

func sharesVendor(a, b []string) bool {
	return slices.ContainsFunc(a, func(v string) bool { return slices.Contains(b, v) })
}
