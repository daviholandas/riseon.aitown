package security

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zero64 is the all-zero digest placeholder of profile-gated self-built images.
var zero64 = strings.Repeat("0", 64)

const (
	hkRunnerImageLine = "${AITOWN_IMAGE_PREFIX:?set AITOWN_IMAGE_PREFIX}/aitown-housekeeper@${AITOWN_HOUSEKEEPER_DIGEST:-sha256:" + "0000000000000000000000000000000000000000000000000000000000000000" + "}"
	hkBrokerImageLine = "BROKER_HOUSEKEEPER_IMAGE: ${AITOWN_HOUSEKEEPER_DIGEST:+${AITOWN_IMAGE_PREFIX:?set AITOWN_IMAGE_PREFIX}/aitown-housekeeper@${AITOWN_HOUSEKEEPER_DIGEST}}"
	hkAPIVolumes      = "      - housekeeper-data:/var/lib/housekeeper\n"
)

func appendFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, rel, string(b)+content)
}

func removeFile(t *testing.T, dir, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, rel)); err != nil {
		t.Fatal(err)
	}
}

// housekeeperMutations covers every ADR-0013 §7 static check: each case breaks exactly one property of the
// housekeeper and must fail exactly that check (plus the documented cascades).
func housekeeperMutations() []mutation {
	const broker = "internal/sandboxbroker/housekeeper.go"
	const docker = "internal/sandboxbroker/housekeeper_docker.go"
	const compose = "hub/compose.yaml"
	const sched = "internal/housekeeper/scheduler.go"
	const allow = "hub/housekeeper/egress-allowlist.yaml"
	const routes = "hub/housekeeper/gateway-routes.yaml"
	const (
		zaiRoute    = "    credential_env: HOUSEKEEPER_ZAI_API_KEY\n    inject: bearer\n    methods: [POST]\n    paths: [/v1/messages]\n"
		minimaxPOST = "    strip_betas: [fine-grained-tool-streaming-2025-05-14, context-1m-2025-08-07]\n    methods: [POST]\n"
	)
	allowAdd := func(host string) []edit {
		return []edit{{file: allow, old: "  - pypi.org\n", new: "  - pypi.org\n  - " + host + "\n"}}
	}
	return []mutation{
		// ---- sec-hk-broker-profile ----
		{name: "hk broker default runtime runc", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `Runtime:  "runsc",`, new: `Runtime:  "runc",`}}},
		{name: "hk broker ValidateRun stops refusing other runtimes", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `rt != "runsc"`, new: `rt != "runc"`}}},
		{name: "hk broker env allowlist admits the MiniMax key", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HOUSEKEEPER_MINIMAX_API_KEY\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker env allowlist admits the Z.ai key", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HOUSEKEEPER_ZAI_API_KEY\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker env allowlist admits a Hermes provider key", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HOUSEKEEPER_MINIMAX_API_KEY_FILE\": true,\n\t\"MINIMAX_API_KEY\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker env allowlist gains an unreviewed name", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HOUSEKEEPER_EXTRA_BASE_URL\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker env allowlist drops a gateway base URL", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: "\t\"HOUSEKEEPER_ZAI_BASE_URL\":     true,\n", new: ""}}, also: []string{"sec-hk-scheduler-admission"}},
		{name: "hk broker env allowlist admits the Telegram token", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HOUSEKEEPER_TELEGRAM_BOT_TOKEN\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker env allowlist admits another token", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HOUSEKEEPER_WRITER_TOKEN\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker env allowlist leaves the HOUSEKEEPER_ namespace", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `"HOUSEKEEPER_MODEL":`, new: "\"HTTPS_PROXY\": true,\n\t\"HOUSEKEEPER_MODEL\":"}}},
		{name: "hk broker buildEnv drops the shared credential-name refusal", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: ` || secretEnvRegexp.MatchString(k)`, new: ``}}},
		{name: "hk broker run request decoder accepts unknown fields", id: "sec-hk-broker-profile",
			edits: []edit{{file: broker, old: `dec.DisallowUnknownFields()`, new: `_ = dec`}}},
		{name: "hk broker payload keeps capabilities", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `[]string{"ALL"}`, new: `[]string{"NET_RAW"}`}}},
		{name: "hk broker payload writable rootfs", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"ReadonlyRootfs": true`, new: `"ReadonlyRootfs": false`}}},
		{name: "hk broker payload privileged", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"Privileged":     false`, new: `"Privileged":     true`}}},
		{name: "hk broker payload runs as root", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"1000:1000"`, new: `"0:0"`}}},
		{name: "hk broker payload hard-codes the runtime", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"Runtime":        spec.Runtime`, new: `"Runtime":        "runc"`}}},
		{name: "hk broker payload drops no-new-privileges", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `[]string{"no-new-privileges:true"}`, new: `[]string{}`}}},
		{name: "hk broker payload binds docker.sock", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"Tmpfs":`, new: "\"Binds\":          []string{\"/var/run/docker.sock:/var/run/docker.sock\"},\n\t\t\"Tmpfs\":"}}},
		{name: "hk broker payload mounts hermes-home", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"Tmpfs":`, new: "\"Mounts\":         []string{\"hermes-home\"},\n\t\t\"Tmpfs\":"}}},
		{name: "hk broker payload adds a capability", id: "sec-hk-broker-profile",
			edits: []edit{{file: docker, old: `"Tmpfs":`, new: "\"CapAdd\":         []string{\"SYS_ADMIN\"},\n\t\t\"Tmpfs\":"}}},

		// ---- sec-hk-runner-image ----
		{name: "hk broker image by tag", id: "sec-hk-runner-image",
			edits: []edit{{file: compose, old: hkBrokerImageLine, new: "BROKER_HOUSEKEEPER_IMAGE: ghcr.io/example-owner/aitown-housekeeper:1.0.0"}}},
		{name: "hk broker image differs from the pulled runner image", id: "sec-hk-runner-image",
			edits: []edit{{file: compose, old: hkBrokerImageLine, new: "BROKER_HOUSEKEEPER_IMAGE: ${AITOWN_HOUSEKEEPER_HUB_DIGEST:+${AITOWN_IMAGE_PREFIX:?set AITOWN_IMAGE_PREFIX}/aitown-housekeeper@${AITOWN_HOUSEKEEPER_HUB_DIGEST}}"}}},
		{name: "hk runner image by tag", id: "sec-hk-runner-image", also: []string{"sec-hub-compose-digests"},
			edits: []edit{{file: compose, old: hkRunnerImageLine, new: "ghcr.io/example-owner/aitown-housekeeper:1.0.0"}}},
		{name: "hk runner digest variable missing from .env.example", id: "sec-hk-runner-image", also: []string{"sec-hub-compose-digests"},
			edits: []edit{{file: "hub/.env.example", old: "AITOWN_HOUSEKEEPER_DIGEST=sha256:" + zero64 + "\n", new: ""}}},
		{name: "hk hub image variable malformed in .env.example", id: "sec-hk-runner-image", also: []string{"sec-hub-compose-digests"},
			edits: []edit{{file: "hub/.env.example", old: "AITOWN_HOUSEKEEPER_HUB_DIGEST=sha256:" + zero64, new: "AITOWN_HOUSEKEEPER_HUB_DIGEST=sha256:abc"}}},
		{name: "hk runner Dockerfile base not pinned", id: "sec-hk-runner-image", also: []string{"sec-images-lock-crossref"},
			edits: []edit{{file: "hub/images/housekeeper/Dockerfile", old: "debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS omp-fetch", new: "debian:bookworm-slim AS omp-fetch"}}},
		{name: "hk runner image runs as root", id: "sec-hk-runner-image",
			edits: []edit{{file: "hub/images/housekeeper/Dockerfile", old: "USER 1000:1000", new: "USER root"}}},
		{name: "hk hub image runs as root", id: "sec-hk-runner-image",
			edits: []edit{{file: "hub/images/housekeeper-hub/Dockerfile", old: "USER 65532:65532\n", new: ""}}},
		{name: "hk runner image bakes a credential into ENV", id: "sec-hk-runner-image",
			edits: []edit{{file: "hub/images/housekeeper/Dockerfile", old: "    GIT_TERMINAL_PROMPT=0", new: "    GIT_TERMINAL_PROMPT=0 \\\n    HOUSEKEEPER_FORGE_TOKEN=x"}}},
		{name: "hk runner omp checksum differs from artifacts.lock.yaml", id: "sec-hk-runner-image", also: []string{"sec-artifacts-lock-crossref"},
			edits: []edit{{file: "security/artifacts.lock.yaml", old: `sha256: "785fbbe9463831d1e5848def84c1f14d5170698347b7f0bb68900c063fcb3c19"`, new: `sha256: "` + strings.Repeat("1", 64) + `"`}}},
		{name: "hk hub-images workflow stops building the runner", id: "sec-hk-runner-image",
			edits: []edit{{file: ".github/workflows/hub-images.yml", old: "credential-gateway, housekeeper, housekeeper-hub]", new: "credential-gateway, housekeeper-hub]"}}},
		{name: "hk hub-images workflow stops building the hub image", id: "sec-hk-runner-image",
			edits: []edit{{file: ".github/workflows/hub-images.yml", old: "credential-gateway, housekeeper, housekeeper-hub]", new: "credential-gateway, housekeeper]"}, {file: ".github/workflows/hub-images.yml", old: "credential-gateway, housekeeper, housekeeper-hub]", new: "credential-gateway, housekeeper]"}}},
		{name: "hk self-built runner listed as a third-party lock entry", id: "sec-hk-runner-image", also: []string{"sec-images-lock-used"},
			edits: []edit{{file: "security/images.lock.yaml", old: "\nblocked: []", new: "  - image: \"ghcr.io/example-owner/aitown-housekeeper:1.0.0\"\n    digest: \"" + otherDigest + "\"\n\nblocked: []"}}},

		// ---- sec-hk-secret-scope ----
		{name: "hk Telegram token in the agent profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-agent.example.yaml", old: "  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n", new: "  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n  TELEGRAM_BOT_TOKEN: \"replace\"\n"}}},
		{name: "hk LLM key in the agent profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-agent.example.yaml", old: "  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n", new: "  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n  ANTHROPIC_API_KEY: \"replace\"\n"}}},
		{name: "hk forge token in the API profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-api.example.yaml", old: "  HOUSEKEEPER_OPERATOR_USER_IDS: \"replace\"\n", new: "  HOUSEKEEPER_OPERATOR_USER_IDS: \"replace\"\n  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n"}}},
		{name: "hk age key in the poller profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-poller.example.yaml", old: "  HOUSEKEEPER_POLLER_TOKEN: \"replace\"\n", new: "  HOUSEKEEPER_POLLER_TOKEN: \"replace\"\n  SOPS_AGE_KEY: \"replace\"\n"}}},
		{name: "hk MiniMax key in the poller profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-poller.example.yaml", old: "  HOUSEKEEPER_POLLER_TOKEN: \"replace\"\n", new: "  HOUSEKEEPER_POLLER_TOKEN: \"replace\"\n  HOUSEKEEPER_MINIMAX_API_KEY: \"replace\"\n"}}},
		{name: "hk Z.ai key in the agent profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-agent.example.yaml", old: "  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n", new: "  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n"}}},
		{name: "hk dashboard session in the gateway profile", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-gateway.example.yaml", old: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n", new: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n  DASHBOARD_SESSION_SECRET: \"replace\"\n"}}},
		{name: "hk gateway profile reuses a Hermes provider key name", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-gateway.example.yaml", old: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n", new: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n  ZAI_API_KEY: \"replace\"\n"}}},
		{name: "hk gateway profile drops the Z.ai key", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-gateway.example.yaml", old: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n", new: ""}}},
		{name: "hk gateway profile gains a forge token", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-gateway.example.yaml", old: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n", new: "  HOUSEKEEPER_ZAI_API_KEY: \"replace\"\n  HOUSEKEEPER_FORGE_TOKEN: \"replace\"\n"}}},
		{name: "hk gateway carries a provider key in its environment", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      CREDENTIAL_GATEWAY_ROUTES: /etc/aitown/housekeeper/gateway-routes.yaml\n", new: "      CREDENTIAL_GATEWAY_ROUTES: /etc/aitown/housekeeper/gateway-routes.yaml\n      HOUSEKEEPER_ZAI_API_KEY: x\n"}}},
		{name: "hk scheduler carries a provider key in its environment", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      HOUSEKEEPER_API_URL: http://aitown-housekeeper-api:8080\n      HOUSEKEEPER_MINIMAX_BASE_URL", new: "      HOUSEKEEPER_API_URL: http://aitown-housekeeper-api:8080\n      HOUSEKEEPER_MINIMAX_API_KEY: x\n      HOUSEKEEPER_MINIMAX_BASE_URL"}}},
		{name: "hk Hermes loads the gateway env file", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      - path: ./hermes/housekeeper-writer.env\n        required: false\n", new: "      - path: ./hermes/housekeeper-writer.env\n        required: false\n      - path: ./housekeeper/gateway.env\n        required: false\n"}}},
		{name: "hk writer profile carries more than the writer token", id: "sec-hk-secret-scope",
			edits: []edit{{file: "secrets/examples/hub-housekeeper-writer.example.yaml", old: "  HOUSEKEEPER_WRITER_TOKEN: \"replace\"\n", new: "  HOUSEKEEPER_WRITER_TOKEN: \"replace\"\n  HOUSEKEEPER_POLLER_TOKEN: \"replace\"\n"}}},
		{name: "hk scheduler also loads the poller env file", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      - ./housekeeper/agent.env\n", new: "      - ./housekeeper/agent.env\n      - ./housekeeper/poller.env\n"}}},
		{name: "hk poller does not load its own env file", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      - ./housekeeper/poller.env\n", new: "      - ./housekeeper/api.env\n"}}},
		{name: "hk Hermes loads the agent env file", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      - path: ./hermes/housekeeper-writer.env\n        required: false\n", new: "      - path: ./hermes/housekeeper-writer.env\n        required: false\n      - path: ./housekeeper/agent.env\n        required: false\n"}}},
		{name: "hk scheduler carries a credential in its environment", id: "sec-hk-secret-scope",
			edits: []edit{{file: compose, old: "      HOUSEKEEPER_ZAI_BASE_URL: http://aitown-housekeeper-gateway:8080/zai\n    volumes:\n      - ./housekeeper/scheduler.yaml", new: "      HOUSEKEEPER_ZAI_BASE_URL: http://aitown-housekeeper-gateway:8080/zai\n      TELEGRAM_BOT_TOKEN: x\n    volumes:\n      - ./housekeeper/scheduler.yaml"}}},

		// ---- sec-hk-network-egress ----
		{name: "hk housekeeper-net not internal", id: "sec-hk-network-egress", also: []string{"sec-hk-service-hardening"},
			edits: []edit{{file: compose, old: "    name: aitown-housekeeper-net\n    internal: true\n", new: "    name: aitown-housekeeper-net\n"}}},
		{name: "hk housekeeper-ops-net not internal", id: "sec-hk-network-egress", also: []string{"sec-hk-service-hardening"},
			edits: []edit{{file: compose, old: "    name: aitown-housekeeper-ops-net\n    internal: true\n", new: "    name: aitown-housekeeper-ops-net\n"}}},
		{name: "hk poller joins the runner network", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "networks: [housekeeper-ops-net, edge-net]", new: "networks: [housekeeper-ops-net, edge-net, housekeeper-net]"}}},
		{name: "hk scheduler joins the runner network", id: "sec-hk-network-egress", also: []string{"sec-hk-scheduler-admission"},
			edits: []edit{{file: compose, old: "    networks: [housekeeper-ops-net]\n", new: "    networks: [housekeeper-ops-net, housekeeper-net]\n"}}},
		{name: "hk Hermes joins the runner network", id: "sec-hk-network-egress", also: []string{"sec-hk-hermes-boundary"},
			edits: []edit{{file: compose, old: "    networks: [internal-net, hermes-net]", new: "    networks: [internal-net, hermes-net, housekeeper-net]"}}},
		{name: "hk runner created on another network", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "BROKER_HOUSEKEEPER_NETWORK: aitown-housekeeper-net", new: "BROKER_HOUSEKEEPER_NETWORK: aitown-hermes-net"}}},
		{name: "hk runner runtime overridden", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "      BROKER_HOUSEKEEPER_NETWORK: aitown-housekeeper-net\n", new: "      BROKER_HOUSEKEEPER_NETWORK: aitown-housekeeper-net\n      BROKER_HOUSEKEEPER_RUNTIME: runc\n"}}},
		{name: "hk runner pinned host outside the runner network", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: `aitown-housekeeper-gateway"`, new: `aitown-housekeeper-gateway,aitown-hermes"`}}},
		{name: "hk runner proxy URL points elsewhere", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "http://aitown-housekeeper-egress-proxy:3128", new: "http://aitown-hermes-egress-proxy:3128"}}},
		{name: "hk egress allowlist adds an unexpected host", id: "sec-hk-network-egress", edits: allowAdd("evil.example.com")},
		{name: "hk egress allowlist adds a metadata IP", id: "sec-hk-network-egress", edits: allowAdd("169.254.169.254")},
		{name: "hk egress allowlist adds a private IP", id: "sec-hk-network-egress", edits: allowAdd("10.0.0.5")},
		{name: "hk egress allowlist adds a CGNAT IP", id: "sec-hk-network-egress", edits: allowAdd("100.64.0.1")},
		{name: "hk egress allowlist adds the metadata host name", id: "sec-hk-network-egress", edits: allowAdd("metadata.google.internal")},
		{name: "hk egress allowlist adds a wildcard", id: "sec-hk-network-egress", edits: allowAdd("*.github.com")},
		{name: "hk egress allowlist reaches the Tailnet", id: "sec-hk-network-egress",
			edits: []edit{{file: allow, old: "allowed_tailnet_hosts: []", new: "allowed_tailnet_hosts: [forge.example.ts.net]"}}},
		{name: "hk egress allowlist opens another CONNECT port", id: "sec-hk-network-egress",
			edits: []edit{{file: allow, old: "connect: [443]", new: "connect: [443, 22]"}}},
		{name: "hk egress proxy mounts another allowlist", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "./housekeeper/egress-allowlist.yaml:", new: "./sandbox/egress-allowlist.yaml:"}}},
		{name: "hk gateway gains a third route", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: zaiRoute + "  - name: telegram\n    upstream: https://api.telegram.org\n    credential_env: TELEGRAM_BOT_TOKEN\n"}}},
		{name: "hk gateway gains a Hermes route", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: zaiRoute + "  - name: google\n    upstream: https://generativelanguage.googleapis.com\n    credential_env: GOOGLE_API_KEY\n    inject: header\n    header: x-goog-api-key\n"}}},
		{name: "hk gateway loses the Z.ai route", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "  - name: zai\n", new: "  - name: zai-renamed\n"}}},
		{name: "hk MiniMax upstream is plain http", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "https://api.minimax.io/anthropic", new: "http://api.minimax.io/anthropic"}}},
		{name: "hk Z.ai upstream is plain http", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "https://api.z.ai/api/anthropic", new: "http://api.z.ai/api/anthropic"}}},
		{name: "hk MiniMax upstream is private", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "https://api.minimax.io/anthropic", new: "https://10.0.0.7"}}},
		{name: "hk Z.ai upstream is the metadata address", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "https://api.z.ai/api/anthropic", new: "https://169.254.169.254"}}},
		{name: "hk Z.ai upstream is a third host", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "https://api.z.ai/api/anthropic", new: "https://api.anthropic.com"}}},
		{name: "hk MiniMax upstream is an unexpected public host", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "https://api.minimax.io/anthropic", new: "https://api.example.com/anthropic"}}},
		{name: "hk MiniMax route uses the Hermes credential", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "HOUSEKEEPER_MINIMAX_API_KEY", new: "MINIMAX_API_KEY"}}},
		{name: "hk Z.ai route uses the Hermes credential", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "HOUSEKEEPER_ZAI_API_KEY", new: "ZAI_API_KEY"}}},
		{name: "hk MiniMax route uses another provider credential", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "HOUSEKEEPER_MINIMAX_API_KEY", new: "ANTHROPIC_API_KEY"}}},
		{name: "hk Z.ai route uses the MiniMax key", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "HOUSEKEEPER_ZAI_API_KEY", new: "HOUSEKEEPER_MINIMAX_API_KEY"}}},
		{name: "hk MiniMax route allows GET", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: minimaxPOST, new: strings.Replace(minimaxPOST, "[POST]", "[POST, GET]", 1)}}},
		{name: "hk Z.ai route drops the method restriction", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: strings.Replace(zaiRoute, "    methods: [POST]\n", "", 1)}}},
		{name: "hk Z.ai route widens the path allowlist", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: strings.Replace(zaiRoute, "[/v1/messages]", "[/v1/messages, /v1/messages/count_tokens]", 1)}}},
		{name: "hk Z.ai route drops the path allowlist", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: strings.Replace(zaiRoute, "    paths: [/v1/messages]\n", "", 1)}}},
		{name: "hk MiniMax route serves the OpenAI chat path", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: minimaxPOST + "    paths: [/v1/messages]\n", new: minimaxPOST + "    paths: [/v1/chat/completions]\n"}}},
		{name: "hk Z.ai route injects through a custom header", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: strings.Replace(zaiRoute, "inject: bearer", "inject: header\n    header: x-api-key", 1)}}},
		{name: "hk Z.ai route gains a root-path host alias", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: zaiRoute + "    hosts: [zai]\n"}}},
		{name: "hk Z.ai route takes its upstream from the environment", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: "    upstream: https://api.z.ai/api/anthropic\n", new: "    upstream_env: ZAI_UPSTREAM\n"}}},
		{name: "hk MiniMax route is a Tailnet upstream", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: minimaxPOST, new: minimaxPOST + "    tailnet: true\n"}}},
		{name: "hk Z.ai route allows direct OAuth", id: "sec-hk-network-egress",
			edits: []edit{{file: routes, old: zaiRoute, new: zaiRoute + "    direct_oauth: true\n"}}},
		{name: "hk egress allowlist reaches the MiniMax host directly", id: "sec-hk-network-egress", edits: allowAdd("api.minimax.io")},
		{name: "hk egress allowlist reaches the Z.ai host directly", id: "sec-hk-network-egress", edits: allowAdd("api.z.ai")},
		{name: "hk runner MiniMax base URL points at the provider", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "HOUSEKEEPER_MINIMAX_BASE_URL: http://aitown-housekeeper-gateway:8080/minimax", new: "HOUSEKEEPER_MINIMAX_BASE_URL: https://api.minimax.io/anthropic"}}},
		{name: "hk runner Z.ai base URL points at the Hermes gateway", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "HOUSEKEEPER_ZAI_BASE_URL: http://aitown-housekeeper-gateway:8080/zai", new: "HOUSEKEEPER_ZAI_BASE_URL: http://aitown-credential-gateway:8080/zai"}}},
		{name: "hk runner Z.ai base URL missing", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "      HOUSEKEEPER_ZAI_BASE_URL: http://aitown-housekeeper-gateway:8080/zai\n", new: ""}}},
		{name: "hk gateway loads another route table", id: "sec-hk-network-egress",
			edits: []edit{{file: compose, old: "CREDENTIAL_GATEWAY_ROUTES: /etc/aitown/housekeeper/gateway-routes.yaml", new: "CREDENTIAL_GATEWAY_ROUTES: /etc/aitown/routes.yaml"}}},

		// ---- sec-hk-api-unpublished ----
		{name: "hk defect API publishes a host port", id: "sec-hk-api-unpublished",
			edits: []edit{{file: compose, old: "    container_name: aitown-housekeeper-api\n", new: "    container_name: aitown-housekeeper-api\n    ports:\n      - \"8080:8080\"\n"}}},
		{name: "hk defect API long-form published port", id: "sec-hk-api-unpublished",
			edits: []edit{{file: compose, old: "    container_name: aitown-housekeeper-api\n", new: "    container_name: aitown-housekeeper-api\n    ports:\n      - target: 8080\n        published: 8080\n"}}},
		{name: "hk defect API on edge-net", id: "sec-hk-api-unpublished", also: []string{"sec-hk-service-hardening"},
			edits: []edit{{file: compose, old: "networks: [housekeeper-net, housekeeper-ops-net, internal-net]", new: "networks: [housekeeper-net, housekeeper-ops-net, internal-net, edge-net]"}}},
		{name: "hk defect API behind Caddy", id: "sec-hk-api-unpublished",
			extra: func(t *testing.T, d string) {
				appendFile(t, d, "hub/caddy/Caddyfile", "\nhousekeeper.{$INTERNAL_DOMAIN} {\n\treverse_proxy aitown-housekeeper-api:8080\n}\n")
			}},
		{name: "hk Caddyfile missing", id: "sec-hk-api-unpublished",
			extra: func(t *testing.T, d string) { removeFile(t, d, "hub/caddy/Caddyfile") }},
		{name: "hk defect API opened in the Tailnet ACL", id: "sec-hk-api-unpublished",
			edits: []edit{{file: "hub/headscale/acl.hujson", old: `"dst": ["tag:hub:22,443"]`, new: `"dst": ["tag:hub:22,443", "aitown-housekeeper-api:8080"]`}}},

		// ---- sec-hk-service-hardening ----
		{name: "hk defect API writable rootfs", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "    container_name: aitown-housekeeper-api\n    read_only: true\n", new: "    container_name: aitown-housekeeper-api\n    read_only: false\n"}}},
		{name: "hk defect API keeps capabilities", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: hkAPIVolumes + "    cap_drop: [ALL]\n", new: hkAPIVolumes}}},
		{name: "hk defect API without no-new-privileges", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "    cap_drop: [ALL]\n    security_opt: [\"no-new-privileges:true\"]\n    networks: [housekeeper-net, housekeeper-ops-net, internal-net]", new: "    cap_drop: [ALL]\n    networks: [housekeeper-net, housekeeper-ops-net, internal-net]"}}},
		{name: "hk defect API mounts hermes-home", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: hkAPIVolumes, new: hkAPIVolumes + "      - hermes-home:/var/lib/aitown/hermes-home\n"}}},
		{name: "hk defect API mounts the product broker socket", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: hkAPIVolumes, new: hkAPIVolumes + "      - broker-sock:/run/sandbox-broker\n"}}},
		{name: "hk defect API bind-mounts a host directory", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: hkAPIVolumes, new: "      - /srv/state:/var/lib/housekeeper\n"}}},
		{name: "hk defect API mounts docker.sock", id: "sec-hk-service-hardening", also: []string{"sec-hk-docker-sock-holders"},
			edits: []edit{{file: compose, old: hkAPIVolumes, new: hkAPIVolumes + "      - /var/run/docker.sock:/var/run/docker.sock\n"}}},
		{name: "hk defect API runs as root", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "    container_name: aitown-housekeeper-api\n", new: "    container_name: aitown-housekeeper-api\n    user: \"0:0\"\n"}}},
		{name: "hk defect API privileged", id: "sec-hk-service-hardening", also: []string{"sec-hk-docker-sock-holders"},
			edits: []edit{{file: compose, old: "    container_name: aitown-housekeeper-api\n", new: "    container_name: aitown-housekeeper-api\n    privileged: true\n"}}},
		{name: "hk egress proxy leaves the opt-in profile", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "  housekeeper-egress-proxy:\n    profiles: [housekeeper]\n", new: "  housekeeper-egress-proxy:\n"}}},
		{name: "hk gateway writable rootfs", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "    container_name: aitown-housekeeper-gateway\n    read_only: true\n", new: "    container_name: aitown-housekeeper-gateway\n"}}},
		{name: "hk poller mounts the housekeeper broker socket", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "      - housekeeper-poller-state:/var/lib/housekeeper\n", new: "      - housekeeper-poller-state:/var/lib/housekeeper\n      - housekeeper-broker-sock:/run/housekeeper-broker\n"}}},
		{name: "hk scheduler mounts the product broker socket", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "      - housekeeper-broker-sock:/run/housekeeper-broker\n    cap_drop", new: "      - housekeeper-broker-sock:/run/housekeeper-broker\n      - broker-sock:/run/sandbox-broker\n    cap_drop"}}},
		{name: "hk scheduler loses cap_drop", id: "sec-hk-service-hardening",
			edits: []edit{{file: compose, old: "      - housekeeper-broker-sock:/run/housekeeper-broker\n    cap_drop: [ALL]\n", new: "      - housekeeper-broker-sock:/run/housekeeper-broker\n"}}},
		{name: "hk housekeeper service removed from compose", id: "sec-hk-service-hardening", also: []string{"sec-hk-network-egress", "sec-hk-secret-scope"},
			edits: []edit{{file: compose, old: "  housekeeper-gateway:\n    profiles: [housekeeper]\n", new: "  housekeeper-gateway-renamed:\n    profiles: [housekeeper]\n"}}},

		// ---- sec-hk-scheduler-admission ----
		{name: "hk broker run request gains a limit field", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: broker, old: "`json:\"defect_id\"`\n", new: "`json:\"defect_id\"`\n\tTTLSeconds int `json:\"ttl_seconds\"`\n"}}},
		{name: "hk broker run request gains a non-limit field", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: broker, old: "`json:\"defect_id\"`\n", new: "`json:\"defect_id\"`\n\tWorkspace string `json:\"workspace\"`\n"}}},
		{name: "hk scheduler reads a limit from the defect", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: "internal/housekeeper/api.go", old: "`json:\"attempts\"`\n", new: "`json:\"attempts\"`\n\tMaxCostUSD float64 `json:\"max_cost_usd\"`\n"}}},
		{name: "hk scheduler env value comes from the defect", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: "s.Cfg.Run.APIURL", new: "cand.APIURL"}}},
		{name: "hk scheduler env forwards a provider key to the runner", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: `"HOUSEKEEPER_API_URL":`, new: "\"HOUSEKEEPER_ZAI_API_KEY\": s.Cfg.ZaiKey,\n\t\t\"HOUSEKEEPER_API_URL\":"}}},
		{name: "hk scheduler env sets a name the broker does not allow", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: `"HOUSEKEEPER_API_URL":`, new: "\"HOUSEKEEPER_MAX_TIME_S\": s.Cfg.MaxTime,\n\t\t\"HOUSEKEEPER_API_URL\":"}}},
		{name: "hk scheduler starts without the admission refusal", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: "reason := s.refusal(status)", new: "reason := s.other(status)"}}},
		{name: "hk scheduler refusal does not return", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: "return s.deferCandidate(cand, reason)", new: "s.deferCandidate(cand, reason)"}}},
		{name: "hk scheduler gains a second container start", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: "_, _ = run, err\n", new: "_, _ = run, err\n\t_, _ = s.Broker.Start(ctx, sandboxbroker.HousekeeperRunRequest{RunID: \"x\"})\n"}}},
		{name: "hk scheduler start request sets an extra field", id: "sec-hk-scheduler-admission",
			edits: []edit{{file: sched, old: "DefectID: cand.ID,", new: "DefectID: cand.ID,\n\t\tMemoryMB: 99,"}}},
		{name: "hk scheduler gains docker.sock", id: "sec-hk-scheduler-admission", also: []string{"sec-hk-service-hardening", "sec-hk-docker-sock-holders"},
			edits: []edit{{file: compose, old: "      - housekeeper-broker-sock:/run/housekeeper-broker\n    cap_drop", new: "      - housekeeper-broker-sock:/run/housekeeper-broker\n      - /var/run/docker.sock:/var/run/docker.sock\n    cap_drop"}}},

		// ---- sec-hk-no-hermes-profile ----
		{name: "hk Hermes plugin for the housekeeper", id: "sec-hk-no-hermes-profile",
			edits: []edit{{file: "factory/config/plugins.yaml", old: "plugins:\n", new: "plugins:\n  housekeeper:\n    profiles: [engineer]\n"}}},
		{name: "hk Hermes profile for the housekeeper", id: "sec-hk-no-hermes-profile",
			edits: []edit{{file: "factory/config/profiles.yaml", old: "profiles:\n", new: "profiles:\n  housekeeper: {}\n"}}},
		{name: "hk plugin attached to a housekeeper profile value", id: "sec-hk-no-hermes-profile",
			edits: []edit{{file: "factory/config/plugins.yaml", old: "profiles: [architect-lead]", new: "profiles: [architect-lead, housekeeper]"}}},
		{name: "hk housekeeper profile directory", id: "sec-hk-no-hermes-profile", also: []string{"sec-factory-sandbox"},
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "factory/profiles/housekeeper/config.yaml", "terminal:\n  backend: local\n")
			}},
		{name: "hk profiles.yaml missing", id: "sec-hk-no-hermes-profile",
			extra: func(t *testing.T, d string) { removeFile(t, d, "factory/config/profiles.yaml") }},

		// ---- sec-hk-docker-sock-holders ----
		{name: "docker.sock in a reverse proxy", id: "sec-hk-docker-sock-holders",
			edits: []edit{{file: compose, old: "  caddy:\n", new: "  caddy:\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n"}}},
		{name: "DOCKER_HOST in the egress proxy", id: "sec-hk-docker-sock-holders",
			edits: []edit{{file: compose, old: "  sandbox-egress-proxy:\n", new: "  sandbox-egress-proxy:\n    environment:\n      DOCKER_HOST: tcp://x:2375\n"}}},
		{name: "privileged credential gateway", id: "sec-hk-docker-sock-holders",
			edits: []edit{{file: compose, old: "  credential-gateway:\n", new: "  credential-gateway:\n    privileged: true\n"}}},
		{name: "host root bind in the credential gateway", id: "sec-hk-docker-sock-holders",
			edits: []edit{{file: compose, old: "  credential-gateway:\n", new: "  credential-gateway:\n    volumes:\n      - /:/host:ro\n"}}},

		// ---- sec-hk-hermes-boundary ----
		{name: "hk Hermes environment carries a housekeeper credential", id: "sec-hk-hermes-boundary", also: []string{"sec-hub-hermes-credential-boundary"},
			edits: []edit{{file: compose, old: "      AITOWN_HOUSEKEEPER_API_URL: http://aitown-housekeeper-api:8080\n", new: "      AITOWN_HOUSEKEEPER_API_URL: http://aitown-housekeeper-api:8080\n      HOUSEKEEPER_POLLER_TOKEN: x\n"}}},
		{name: "hk Hermes mounts a housekeeper volume", id: "sec-hk-hermes-boundary",
			edits: []edit{{file: compose, old: "      - hermes-home:/var/lib/aitown/hermes-home\n", new: "      - hermes-home:/var/lib/aitown/hermes-home\n      - housekeeper-data:/var/lib/housekeeper\n"}}},
		{name: "hk Hermes mounts the housekeeper broker socket", id: "sec-hk-hermes-boundary",
			edits: []edit{{file: compose, old: "      - hermes-home:/var/lib/aitown/hermes-home\n", new: "      - hermes-home:/var/lib/aitown/hermes-home\n      - housekeeper-broker-sock:/run/housekeeper-broker\n"}}},
		{name: "hk sandbox allowlist gains GitHub", id: "sec-hk-hermes-boundary", also: []string{"sec-hub-sandbox-egress"},
			edits: []edit{{file: "hub/sandbox/egress-allowlist.yaml", old: "  - proxy.golang.org\n", new: "  - proxy.golang.org\n  - api.github.com\n"}}},
		{name: "hk Hermes allowlist gains GitHub", id: "sec-hk-hermes-boundary", also: []string{"sec-hub-hermes-credential-boundary"},
			edits: []edit{{file: "hub/hermes/egress-allowlist.yaml", old: "  - chatgpt.com\n", new: "  - chatgpt.com\n  - codeload.github.com\n"}}},
		{name: "hk Hermes allowlist missing", id: "sec-hk-hermes-boundary", also: []string{"sec-hub-hermes-credential-boundary"},
			extra: func(t *testing.T, d string) { removeFile(t, d, "hub/hermes/egress-allowlist.yaml") }},
	}
}
