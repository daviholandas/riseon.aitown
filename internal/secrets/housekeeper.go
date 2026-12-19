package secrets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

// Factory Housekeeper profiles (ADR-0013 §6). Every profile is optional: the housekeeper is an opt-in Hub feature, so
// the setup wizards never prompt for these profiles and a Hub without them deploys unchanged. Operators import them
// with `aitown configure secrets import-file <profile>` and deliver them with `aitown configure secrets apply`.
//
// Each profile is streamed to exactly one env file consumed by exactly one component. The credential boundary the ADR
// requires is enforced here, before anything reaches the Hub: a profile accepts only its own keys (so no LLM key,
// Telegram token or age key can ride along in another housekeeper file), the three machine tokens are distinct, the
// API holds only their SHA-256 digests, and the profiles that carry a token must agree with those digests.
const (
	HousekeeperAPIProfile     = "hub-housekeeper-api"
	HousekeeperWriterProfile  = "hub-housekeeper-writer"
	HousekeeperPollerProfile  = "hub-housekeeper-poller"
	HousekeeperAgentProfile   = "hub-housekeeper-agent"
	HousekeeperGatewayProfile = "hub-housekeeper-gateway"

	// HousekeeperEnvDir holds the env files of the housekeeper's own Hub services.
	HousekeeperEnvDir = config.HubStackDir + "/housekeeper"
	// HousekeeperWriterEnvDest is the optional Hermes env_file (hub/compose.yaml hermes) that holds the writer token
	// the factory plugin presents to the defect API. It lives next to Hermes' own env files, never under housekeeper/.
	HousekeeperWriterEnvDest = config.HubStackDir + "/hermes/housekeeper-writer.env"

	// HousekeeperMinimaxKey and HousekeeperZaiKey are the dedicated, budgeted provider keys held only by the
	// housekeeper gateway instance, one per LLM provider the Housekeeper may use (MiniMax and Z.ai). They are
	// deliberately not gatewayBindings: Hermes never derives a placeholder or base URL from them.
	HousekeeperMinimaxKey = "HOUSEKEEPER_MINIMAX_API_KEY"
	HousekeeperZaiKey     = "HOUSEKEEPER_ZAI_API_KEY"

	// housekeeperLegacyLLMKey is the single-provider key name that the two keys above replaced; the profile refuses it.
	housekeeperLegacyLLMKey = "HOUSEKEEPER_LLM_API_KEY"
)

const housekeeperKeyPrefix = "HOUSEKEEPER_"

// HousekeeperTokenDigest returns the lowercase hex SHA-256 the defect API stores for a machine token. Operators can
// compute the same value with `printf %s "$TOKEN" | sha256sum`.
func HousekeeperTokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type housekeeperSpec struct {
	required []string
	optional []string
	// check validates the value shapes after the key set was accepted.
	check func(v map[string]string) error
}

var (
	digestRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	posIntRE     = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	userIDRE     = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
	forgeRepoRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	chatIDRE     = regexp.MustCompile(`^-?[1-9][0-9]{0,18}$`)
	llmKeyMinLen = 16
)

// Optional numeric configuration the API accepts through its profile (cap and size ceilings, calibrated from ADR §8).
var housekeeperAPINumeric = []string{
	"HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT",
	"HOUSEKEEPER_MAX_LEASES_PER_DAY",
	"HOUSEKEEPER_MAX_CONCURRENT",
	"HOUSEKEEPER_COMMENT_MAX_CHARS",
	"HOUSEKEEPER_LEASE_TTL_MAX_S",
}

var housekeeperSpecs = map[string]housekeeperSpec{
	HousekeeperAPIProfile: {
		required: []string{
			"HOUSEKEEPER_AGENT_TOKEN_SHA256", "HOUSEKEEPER_POLLER_TOKEN_SHA256", "HOUSEKEEPER_WRITER_TOKEN_SHA256",
			"HOUSEKEEPER_OPERATOR_USER_IDS",
		},
		optional: append([]string{"HOUSEKEEPER_FORGE_REPO", "HOUSEKEEPER_FORGE_READ_TOKEN"}, housekeeperAPINumeric...),
		check:    checkHousekeeperAPI,
	},
	HousekeeperWriterProfile: {
		required: []string{"HOUSEKEEPER_WRITER_TOKEN"},
		check: func(v map[string]string) error {
			return checkMachineTokens(v, "HOUSEKEEPER_WRITER_TOKEN")
		},
	},
	HousekeeperPollerProfile: {
		required: []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_OPERATOR_CHAT_ID", "TELEGRAM_OPERATOR_USER_IDS", "HOUSEKEEPER_POLLER_TOKEN"},
		check:    checkHousekeeperPoller,
	},
	HousekeeperAgentProfile: {
		required: []string{"HOUSEKEEPER_AGENT_TOKEN", "HOUSEKEEPER_FORGE_TOKEN"},
		check: func(v map[string]string) error {
			return checkMachineTokens(v, "HOUSEKEEPER_AGENT_TOKEN")
		},
	},
	HousekeeperGatewayProfile: {
		optional: []string{HousekeeperMinimaxKey, HousekeeperZaiKey},
		check:    checkHousekeeperGateway,
	},
}

// checkHousekeeperGateway requires each provider key present to be well formed and the two keys to differ. At least
// one key is always present: a profile without any is refused earlier as an empty manifest, and every other key is
// outside the contract.
func checkHousekeeperGateway(v map[string]string) error {
	for _, p := range housekeeperProviders {
		if k, ok := v[p.keyName]; ok && (len(k) < llmKeyMinLen || strings.ContainsAny(k, " \t")) {
			return fmt.Errorf("%s must be a provider key of at least %d characters without whitespace", p.keyName, llmKeyMinLen)
		}
	}
	if v[HousekeeperMinimaxKey] != "" && v[HousekeeperMinimaxKey] == v[HousekeeperZaiKey] {
		return fmt.Errorf("%s and %s must be different keys: each provider needs its own", HousekeeperMinimaxKey, HousekeeperZaiKey)
	}
	return nil
}

// housekeeperProvider is one LLM provider the Housekeeper may use: its omp catalog id, the gateway key that
// authenticates it, a display label and the default model (initial choices, not benchmark-backed).
type housekeeperProvider struct {
	id, keyName, label, flag, defaultModel string
}

var housekeeperProviders = []housekeeperProvider{
	{"minimax-code", HousekeeperMinimaxKey, "MiniMax", "minimax", DefaultHousekeeperModel},
	{"zai", HousekeeperZaiKey, "Z.ai", "zai", DefaultHousekeeperFallbackModel},
}

const (
	// DefaultHousekeeperModel and DefaultHousekeeperFallbackModel are the initial, configurable chain. They are not
	// backed by a benchmark; the fallback is always a model of the other provider.
	DefaultHousekeeperModel         = "minimax-code/MiniMax-M4"
	DefaultHousekeeperFallbackModel = "zai/glm-5.4"
)

// housekeeperProviderOf returns the provider of a <provider>/<model> selector.
func housekeeperProviderOf(model string) (housekeeperProvider, bool) {
	id, _, _ := strings.Cut(model, "/")
	for _, p := range housekeeperProviders {
		if p.id == id {
			return p, true
		}
	}
	return housekeeperProvider{}, false
}

// ValidateHousekeeperModels checks the shape of the model chain: both selectors are <provider>/<model> on the two
// supported providers, and the fallback belongs to the other provider than the primary.
func ValidateHousekeeperModels(primary, fallback string) error {
	var providers [2]housekeeperProvider
	for i, c := range []struct{ role, model string }{{"HOUSEKEEPER_MODEL", primary}, {"HOUSEKEEPER_FALLBACK_MODEL", fallback}} {
		if !housekeeperModelRE.MatchString(c.model) {
			return fmt.Errorf("%s %q must look like <provider>/<model>, for example %s", c.role, c.model, DefaultHousekeeperModel)
		}
		p, ok := housekeeperProviderOf(c.model)
		if !ok {
			return fmt.Errorf("%s %q: the provider must be minimax-code or zai", c.role, c.model)
		}
		providers[i] = p
	}
	if providers[0].id == providers[1].id {
		return fmt.Errorf("HOUSEKEEPER_MODEL and HOUSEKEEPER_FALLBACK_MODEL are both on %s: the fallback must be a model of the other provider", providers[0].id)
	}
	return nil
}

// housekeeperCatalog lists the optional housekeeper profiles; Catalog appends them after the core profiles.
func housekeeperCatalog(secDir string) []Profile {
	mk := func(name, file, dest, desc string) Profile {
		return Profile{Name: name, Target: "hub", FilePath: secDir + "/" + file, RemoteDest: dest, Kind: "hub-env", Optional: true, Description: desc}
	}
	return []Profile{
		mk(HousekeeperAPIProfile, "hub-housekeeper-api.sops.yaml", HousekeeperEnvDir+"/api.env",
			"Housekeeper defect API: token digests, operator allowlist, caps and optional read-only forge credential"),
		mk(HousekeeperWriterProfile, "hub-housekeeper-writer.sops.yaml", HousekeeperWriterEnvDest,
			"Housekeeper writer token read by the factory plugin inside Hermes (optional Hermes env_file)"),
		mk(HousekeeperPollerProfile, "hub-housekeeper-poller.sops.yaml", HousekeeperEnvDir+"/poller.env",
			"AITown Housekeeper Telegram bot token, operator allowlist and poller token (poller only)"),
		mk(HousekeeperAgentProfile, "hub-housekeeper-agent.sops.yaml", HousekeeperEnvDir+"/agent.env",
			"Housekeeper runner agent token and branch-push/PR forge token (read by the scheduler; no LLM key)"),
		mk(HousekeeperGatewayProfile, "hub-housekeeper-gateway.sops.yaml", HousekeeperEnvDir+"/gateway.env",
			"Dedicated budgeted MiniMax and/or Z.ai keys held only by the housekeeper credential-gateway instance"),
	}
}

// IsHousekeeperProfile reports whether name is one of the optional housekeeper profiles.
func IsHousekeeperProfile(name string) bool {
	_, ok := housekeeperSpecs[name]
	return ok
}

// ValidateHousekeeperProfile checks one decrypted (or about to be encrypted) housekeeper profile and returns its
// key/values. Errors name keys only, never values.
func ValidateHousekeeperProfile(name, plaintext string) (map[string]string, error) {
	spec, ok := housekeeperSpecs[name]
	if !ok {
		return nil, fmt.Errorf("%q is not a housekeeper profile", name)
	}
	vals, err := hubEnvMap(plaintext)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if vals == nil {
		return nil, fmt.Errorf("%s must be a Secret manifest with data/stringData", name)
	}
	if _, legacy := vals[housekeeperLegacyLLMKey]; legacy && name == HousekeeperGatewayProfile {
		return nil, fmt.Errorf("%s no longer accepts %s: use %s and/or %s (one dedicated key per provider)",
			name, housekeeperLegacyLLMKey, HousekeeperMinimaxKey, HousekeeperZaiKey)
	}
	allowed := map[string]bool{}
	for _, k := range spec.required {
		allowed[k] = true
	}
	for _, k := range spec.optional {
		allowed[k] = true
	}
	var unknown []string
	for k := range vals {
		if !allowed[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("%s holds keys outside its contract: %s (allowed: %s)", name,
			strings.Join(unknown, ", "), strings.Join(sortedList(allowed), ", "))
	}
	for _, k := range spec.required {
		if strings.TrimSpace(vals[k]) == "" {
			return nil, fmt.Errorf("%s is missing %s", name, k)
		}
	}
	for k, v := range vals {
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("%s.%s is empty (remove the key to leave it unset)", name, k)
		}
		if strings.Contains(v, "replace-") || strings.Contains(v, "example.com") || v == CredentialPlaceholder {
			return nil, fmt.Errorf("%s.%s still holds a template placeholder", name, k)
		}
	}
	if err := spec.check(vals); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return vals, nil
}

func sortedList(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkMachineTokens requires the named keys to be 256-bit random hex (`openssl rand -hex 32`).
func checkMachineTokens(v map[string]string, keys ...string) error {
	for _, k := range keys {
		if !tokenPattern.MatchString(v[k]) {
			return fmt.Errorf("%s must be 64 hex characters (generate with `openssl rand -hex 32`)", k)
		}
	}
	return nil
}

func checkUserIDs(key, value string) error {
	seen := map[string]bool{}
	for _, id := range strings.Split(value, ",") {
		id = strings.TrimSpace(id)
		if !userIDRE.MatchString(id) {
			return fmt.Errorf("%s must be a comma-separated list of numeric Telegram user ids", key)
		}
		if seen[id] {
			return fmt.Errorf("%s lists a user id twice", key)
		}
		seen[id] = true
	}
	return nil
}

func checkHousekeeperAPI(v map[string]string) error {
	digests := []string{"HOUSEKEEPER_AGENT_TOKEN_SHA256", "HOUSEKEEPER_POLLER_TOKEN_SHA256", "HOUSEKEEPER_WRITER_TOKEN_SHA256"}
	seen := map[string]string{}
	for _, k := range digests {
		if !digestRE.MatchString(v[k]) {
			return fmt.Errorf("%s must be a lowercase 64-hex SHA-256 digest (`printf %%s \"$TOKEN\" | sha256sum`)", k)
		}
		if other, dup := seen[v[k]]; dup {
			return fmt.Errorf("%s and %s must differ: each scope needs its own token", other, k)
		}
		seen[v[k]] = k
	}
	if err := checkUserIDs("HOUSEKEEPER_OPERATOR_USER_IDS", v["HOUSEKEEPER_OPERATOR_USER_IDS"]); err != nil {
		return err
	}
	for _, k := range housekeeperAPINumeric {
		if val, ok := v[k]; ok && !posIntRE.MatchString(val) {
			return fmt.Errorf("%s must be a positive integer", k)
		}
	}
	repo, hasRepo := v["HOUSEKEEPER_FORGE_REPO"]
	_, hasToken := v["HOUSEKEEPER_FORGE_READ_TOKEN"]
	if hasRepo != hasToken {
		return errors.New("HOUSEKEEPER_FORGE_REPO and HOUSEKEEPER_FORGE_READ_TOKEN enable merge verification together; set both or neither")
	}
	if hasRepo && !forgeRepoRE.MatchString(repo) {
		return errors.New("HOUSEKEEPER_FORGE_REPO must be <owner>/<repo>")
	}
	return nil
}

func checkHousekeeperPoller(v map[string]string) error {
	if !telegramBot.MatchString(v["TELEGRAM_BOT_TOKEN"]) {
		return errors.New("TELEGRAM_BOT_TOKEN must be a Bot API token (<id>:<secret>) from BotFather")
	}
	if !chatIDRE.MatchString(v["TELEGRAM_OPERATOR_CHAT_ID"]) {
		return errors.New("TELEGRAM_OPERATOR_CHAT_ID must be a numeric chat id")
	}
	if err := checkUserIDs("TELEGRAM_OPERATOR_USER_IDS", v["TELEGRAM_OPERATOR_USER_IDS"]); err != nil {
		return err
	}
	return checkMachineTokens(v, "HOUSEKEEPER_POLLER_TOKEN")
}

// checkHousekeeperConsistency cross-checks the housekeeper profiles that are present together: token digests match
// the tokens, the poller bot is not the Hermes factory bot, and the read-only forge credential is not the push token.
// vals is keyed by profile name (including CredentialGatewayProfile when the poller's bot must be compared with it).
func checkHousekeeperConsistency(vals map[string]map[string]string) error {
	api := vals[HousekeeperAPIProfile]
	pair := func(profile, tokenKey, digestKey string) error {
		tok, ok := vals[profile][tokenKey]
		if !ok || api == nil {
			return nil
		}
		if HousekeeperTokenDigest(tok) != api[digestKey] {
			return fmt.Errorf("%s.%s does not match %s in %s", profile, tokenKey, digestKey, HousekeeperAPIProfile)
		}
		return nil
	}
	for _, c := range [][3]string{
		{HousekeeperAgentProfile, "HOUSEKEEPER_AGENT_TOKEN", "HOUSEKEEPER_AGENT_TOKEN_SHA256"},
		{HousekeeperPollerProfile, "HOUSEKEEPER_POLLER_TOKEN", "HOUSEKEEPER_POLLER_TOKEN_SHA256"},
		{HousekeeperWriterProfile, "HOUSEKEEPER_WRITER_TOKEN", "HOUSEKEEPER_WRITER_TOKEN_SHA256"},
	} {
		if err := pair(c[0], c[1], c[2]); err != nil {
			return err
		}
	}
	if bot, ok := vals[HousekeeperPollerProfile]["TELEGRAM_BOT_TOKEN"]; ok && bot == vals[CredentialGatewayProfile]["TELEGRAM_BOT_TOKEN"] {
		return fmt.Errorf("%s must use its own AITown Housekeeper bot, distinct from the Hermes bot in %s", HousekeeperPollerProfile, CredentialGatewayProfile)
	}
	if push, ok := vals[HousekeeperAgentProfile]["HOUSEKEEPER_FORGE_TOKEN"]; ok && push == api["HOUSEKEEPER_FORGE_READ_TOKEN"] {
		return errors.New("HOUSEKEEPER_FORGE_TOKEN (push, runner) and HOUSEKEEPER_FORGE_READ_TOKEN (read-only, API) must be different credentials")
	}
	if hermes := vals[CredentialGatewayProfile]; hermes != nil {
		for _, p := range housekeeperProviders {
			k, ok := vals[HousekeeperGatewayProfile][p.keyName]
			if !ok || strings.TrimSpace(k) == "" {
				continue
			}
			for name, v := range hermes {
				if v == k {
					return fmt.Errorf("%s must be a dedicated key: it matches %s in %s", p.keyName, name, CredentialGatewayProfile)
				}
			}
		}
	}
	return nil
}

// rejectHousekeeperKeys keeps housekeeper names out of the profiles Hermes receives wholesale. Only the writer token
// reaches Hermes, and only through hub-housekeeper-writer.
func rejectHousekeeperKeys(profile string, vals map[string]string) error {
	var bad []string
	for k := range vals {
		if strings.HasPrefix(k, housekeeperKeyPrefix) {
			bad = append(bad, k)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	return fmt.Errorf("%s must not hold housekeeper keys (%s); housekeeper credentials have their own hub-housekeeper-* profiles", profile, strings.Join(bad, ", "))
}

// decryptHousekeeperProfiles decrypts and validates every housekeeper profile present for the target, cross-checks
// them, and returns their plaintext keyed by profile so Apply does not decrypt twice. It also loads the credential
// gateway profile when the poller or the housekeeper gateway is present, to prove the two Telegram bots differ and
// that no housekeeper provider key is shared with Hermes.
func decryptHousekeeperProfiles(ctx context.Context, runner CommandRunner, target, repoDir string) (map[string]string, error) {
	if target == "spoke" {
		return nil, nil
	}
	plain := map[string]string{}
	vals := map[string]map[string]string{}
	for _, prof := range Catalog(repoDir) {
		if !IsHousekeeperProfile(prof.Name) {
			continue
		}
		if _, err := os.Stat(prof.FilePath); errors.Is(err, os.ErrNotExist) {
			continue
		}
		text, err := Decrypt(ctx, runner, prof.FilePath)
		if err != nil {
			return nil, err
		}
		v, err := ValidateHousekeeperProfile(prof.Name, text)
		if err != nil {
			return nil, err
		}
		plain[prof.Name], vals[prof.Name] = text, v
	}
	if len(plain) == 0 {
		return nil, nil
	}
	_, hasPoller := vals[HousekeeperPollerProfile]
	_, hasGateway := vals[HousekeeperGatewayProfile]
	if hasPoller || hasGateway {
		gw, _ := FindProfile(repoDir, CredentialGatewayProfile)
		if _, err := os.Stat(gw.FilePath); err == nil {
			text, err := Decrypt(ctx, runner, gw.FilePath)
			if err != nil {
				return nil, err
			}
			gv, err := hubEnvMap(text)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", CredentialGatewayProfile, err)
			}
			plain[CredentialGatewayProfile], vals[CredentialGatewayProfile] = text, gv
		}
	}
	if err := checkHousekeeperConsistency(vals); err != nil {
		return nil, err
	}
	return plain, nil
}
