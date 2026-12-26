package secrets

import (
	"fmt"
	"sort"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

// Credential gateway wiring (ADR-0010). The `hub-credential-gateway` profile holds the real provider and platform
// credentials and is streamed ONLY to the gateway's env file. Hermes receives a derived file with an opaque
// placeholder plus the *_BASE_URL pointing at the gateway, and only for the credentials that exist, so Hermes never
// believes a provider is configured when the gateway cannot serve it.
const (
	// CredentialGatewayProfile is the SOPS profile name of the gateway credentials.
	CredentialGatewayProfile = "hub-credential-gateway"
	// CredentialGatewayURL is the gateway address inside aitown-hermes-net.
	CredentialGatewayURL = "http://aitown-credential-gateway:8080"
	// FirecrawlGatewayURL is the gateway's network alias that serves the firecrawl route at its root (firecrawl-py
	// drops the path of FIRECRAWL_API_URL; hub/compose.yaml aliases, routes.yaml `hosts`).
	FirecrawlGatewayURL = "http://aitown-firecrawl:8080"
	// CredentialPlaceholder is what Hermes holds instead of a credential; it is useless outside the gateway.
	CredentialPlaceholder = "aitown-credential-gateway"
	// HermesGatewayEnvDest is the derived Hermes env file (hub/compose.yaml hermes env_file).
	HermesGatewayEnvDest = config.HubStackDir + "/hermes/credential-gateway.env"
)

type envPair struct{ key, value string }

// gatewayBindings maps each gateway credential to the variables Hermes needs to use it through the gateway.
// Keep in sync with hub/credential-gateway/routes.yaml (route names and credential_env).
var gatewayBindings = map[string][]envPair{
	"ANTHROPIC_API_KEY": {
		{"ANTHROPIC_API_KEY", CredentialPlaceholder},
		{"ANTHROPIC_BASE_URL", CredentialGatewayURL + "/anthropic"},
	},
	"OPENAI_API_KEY": {
		{"OPENAI_API_KEY", CredentialPlaceholder},
		{"OPENAI_BASE_URL", CredentialGatewayURL + "/openai/v1"},
	},
	"KILOCODE_API_KEY": {
		{"KILOCODE_API_KEY", CredentialPlaceholder},
		{"KILOCODE_BASE_URL", CredentialGatewayURL + "/kilocode"},
	},
	// Hermes' Anthropic SDK appends /v1/messages to the base URL (its own MiniMax default ends in /anthropic).
	"MINIMAX_API_KEY": {
		{"MINIMAX_API_KEY", CredentialPlaceholder},
		{"MINIMAX_BASE_URL", CredentialGatewayURL + "/minimax/anthropic"},
	},
	// The `zai` provider reads GLM_BASE_URL and any of GLM_API_KEY / ZAI_API_KEY / Z_AI_API_KEY (Z.AI Coding Plan).
	"ZAI_API_KEY": {
		{"ZAI_API_KEY", CredentialPlaceholder},
		{"GLM_API_KEY", CredentialPlaceholder},
		{"GLM_BASE_URL", CredentialGatewayURL + "/zai/api/coding/paas/v4"},
	},
	"GOOGLE_API_KEY": {
		{"GOOGLE_API_KEY", CredentialPlaceholder},
		{"GEMINI_API_KEY", CredentialPlaceholder},
		// Host root: Hermes appends the Gemini API version itself.
		{"GEMINI_BASE_URL", CredentialGatewayURL + "/google"},
	},
	// Bot API token shape (`<id>:<secret>`); the gateway replaces the whole path segment. The Bot API base URL is
	// configured by the factory installer from AITOWN_TELEGRAM_BOT_API_URL (hub/compose.yaml).
	"TELEGRAM_BOT_TOKEN": {
		{"TELEGRAM_BOT_TOKEN", "0:" + CredentialPlaceholder},
	},
	// The plugin already calls the gateway (AITOWN_WOODPECKER_URL in hub/compose.yaml); it only needs a token value.
	"AITOWN_WOODPECKER_TOKEN": {
		{"AITOWN_WOODPECKER_TOKEN", CredentialPlaceholder},
	},
	// Web search and page reading (ADR-0011); the route enforces URL provenance.
	"FIRECRAWL_API_KEY": {
		{"FIRECRAWL_API_KEY", CredentialPlaceholder},
		{"FIRECRAWL_API_URL", FirecrawlGatewayURL},
	},
}

// Spoke observation keys, written by `aitown configure secrets bootstrap-observer` (never typed by the operator, so
// they are not prompted for). Hermes only learns the gateway URLs; tokens and CA never leave the gateway.
const (
	observerTokenKey = "AITOWN_OBSERVER_TOKEN"
	observerCAKey    = "AITOWN_OBSERVER_CA" // public CA of the K3s API, used by the gateway only
	vmReadTokenKey   = "AITOWN_VM_READ_TOKEN"
)

var observerBindings = map[string][]envPair{
	observerTokenKey: {{"AITOWN_OBSERVER_URL", CredentialGatewayURL + "/kube"}},
	observerCAKey:    nil,
	vmReadTokenKey:   {{"AITOWN_VICTORIAMETRICS_URL", CredentialGatewayURL + "/victoriametrics"}},
}

// Optional private-import keys form ONE group of five, provisioned explicitly by `aitown configure integrations
// github` (or the headless `aitown configure secrets bootstrap-import`) and never prompted by the setup wizard, so they
// are not in gatewayBindings and not in GatewayCredentialNames. Hermes only learns the fixed gateway URL, and only when
// the whole group is configured; the App id, installation id, private key and importer token stay in the gateway.
// Repository authorization belongs to GitHub (the installation's selected repositories), so no repository list exists.
var importBindings = map[string][]envPair{
	importAppIDKey:          nil,
	importInstallationIDKey: nil,
	importAppPrivateKeyKey:  {{"AITOWN_FORGEJO_IMPORT_GATEWAY_URL", CredentialGatewayURL + "/forgejo-import"}},
	importOrgKey:            nil,
	importTokenKey:          nil,
}

// Optional repository activation keys form ONE group of two, not prompted by the setup wizard. Hermes only learns the
// fixed gateway URL; the Woodpecker admin token and the organization stay in the gateway.
const (
	woodpeckerAdminTokenKey  = "AITOWN_WOODPECKER_ADMIN_TOKEN"
	woodpeckerActivateOrgKey = "AITOWN_WOODPECKER_ACTIVATE_ORG"
)

var woodpeckerActivateBindings = map[string][]envPair{
	woodpeckerAdminTokenKey:  {{"AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL", CredentialGatewayURL + "/woodpecker-activate"}},
	woodpeckerActivateOrgKey: nil,
}

func sortedKeys(maps ...map[string][]envPair) []string {
	var out []string
	for _, m := range maps {
		for k := range m {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// GatewayCredentialNames lists the credentials an operator may supply for the gateway profile.
func GatewayCredentialNames() []string {
	return sortedKeys(gatewayBindings)
}

// HermesGatewayEnv derives the Hermes placeholder env file from the decrypted gateway profile. It rejects keys the
// gateway does not route (a forge token or a typo would otherwise sit unused in the gateway, or be missed).
func HermesGatewayEnv(plaintext string) (string, error) {
	vals, err := hubEnvMap(plaintext)
	if err != nil {
		return "", err
	}
	if vals == nil {
		return "", fmt.Errorf("%s must be a Secret manifest with data/stringData", CredentialGatewayProfile)
	}
	if _, obsolete := vals[obsoleteImportGitHubTokenKey]; obsolete {
		return "", fmt.Errorf("%s holds the obsolete %s; remove it and run `aitown configure integrations github` with a GitHub App (there is no personal-access-token fallback)",
			CredentialGatewayProfile, obsoleteImportGitHubTokenKey)
	}
	if _, legacy := vals[legacyImportRepositoriesKey]; legacy {
		return "", fmt.Errorf("%s holds the obsolete %s repository allowlist; GitHub installation permissions now authorize repositories. Run `aitown configure integrations github` (or `aitown configure secrets bootstrap-import`) to erase it",
			CredentialGatewayProfile, legacyImportRepositoriesKey)
	}
	importConfigured := false
	for key := range importBindings {
		importConfigured = importConfigured || strings.TrimSpace(vals[key]) != ""
	}
	if importConfigured {
		for _, key := range sortedKeys(importBindings) {
			if strings.TrimSpace(vals[key]) == "" {
				return "", fmt.Errorf("private imports require every GitHub App import field; missing %s", key)
			}
		}
	}
	activateConfigured := false
	for key := range woodpeckerActivateBindings {
		activateConfigured = activateConfigured || strings.TrimSpace(vals[key]) != ""
	}
	if activateConfigured {
		for _, key := range sortedKeys(woodpeckerActivateBindings) {
			if strings.TrimSpace(vals[key]) == "" {
				return "", fmt.Errorf("repository activation requires both Woodpecker activation fields; missing %s", key)
			}
		}
	}
	var unknown []string
	for k := range vals {
		_, supplied := gatewayBindings[k]
		_, imported := importBindings[k]
		_, activate := woodpeckerActivateBindings[k]
		if _, observer := observerBindings[k]; !supplied && !observer && !imported && !activate {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return "", fmt.Errorf("%s holds keys the credential gateway does not route: %s (allowed: %s)",
			CredentialGatewayProfile, strings.Join(unknown, ", "), strings.Join(GatewayCredentialNames(), ", "))
	}
	var b strings.Builder
	b.WriteString("# Generated by `aitown configure secrets apply` from the hub-credential-gateway profile. Placeholders only:\n")
	b.WriteString("# the real credentials live in the credential gateway (ADR-0010). Do not edit.\n")
	for _, name := range sortedKeys(gatewayBindings, observerBindings, importBindings, woodpeckerActivateBindings) {
		if strings.TrimSpace(vals[name]) == "" {
			continue
		}
		pairs := append(append([]envPair(nil), gatewayBindings[name]...), observerBindings[name]...)
		pairs = append(append(pairs, importBindings[name]...), woodpeckerActivateBindings[name]...)
		for _, p := range pairs {
			b.WriteString(p.key)
			b.WriteByte('=')
			b.WriteString(formatDotenvValue(p.value))
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}
