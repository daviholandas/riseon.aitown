.PHONY: e2e-hub preflight validate cli-build cli-test cli-install broker-build egress-proxy-build credential-gateway-build test bootstrap-vps-tools setup-hub-plan setup-hub secrets-apply provision host-key-trust hub-toolchains-sync hub-images-build hub-images-verify hub-images-pull security-scan hermes-lock hub-env-sync backup-restore-drill freshness

SHELL := /bin/bash

APPROVE_PLAN ?=
TARGET ?= hub

cli-build:
	@mise x go -- go build -o bin/aitown ./cmd/aitown

broker-build:
	@mise x go -- go build -o bin/sandbox-broker ./cmd/sandbox-broker

egress-proxy-build:
	@mise x go -- go build -o bin/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

credential-gateway-build:
	@mise x go -- go build -o bin/credential-gateway ./cmd/credential-gateway

cli-test:
	@mise x go sops age -- bash -c "CGO_ENABLED=1 go vet ./... && CGO_ENABLED=1 go test -race ./..."

cli-install:
	@MISE_AUTO_INSTALL=false mise x go -- go install ./cmd/aitown

test: cli-test

validate:
	@bash scripts/validate.sh

preflight: cli-build
	@./bin/aitown provision preflight

bootstrap-vps-tools:
	@bash bootstrap/install-vps-tools.sh

setup-hub-plan:
	@aitown setup --role hub --dry-run --json

setup-hub:
	@test -n "$(APPROVE_PLAN)" || { echo "ERROR: APPROVE_PLAN=<hash> is required (run: sudo aitown setup --role hub --dry-run --json)" >&2; exit 1; }
	@aitown setup --role hub --approve-plan "$(APPROVE_PLAN)" --json

provision: cli-build
	@./bin/aitown provision --target "$(TARGET)" --approve-plan "$(APPROVE_PLAN)"

secrets-apply: cli-build
	@./bin/aitown secrets apply --target "$(TARGET)" --json

host-key-trust: cli-build
	@test -n "$(HOST)" || { echo "ERROR: HOST=<ip-or-dns> is required" >&2; exit 1; }
	@test -n "$(FINGERPRINT)" || { echo "ERROR: FINGERPRINT=SHA256:... is required" >&2; exit 1; }
	@./bin/aitown provision host-key trust --host "$(HOST)" --fingerprint "$(FINGERPRINT)"

hub-toolchains-sync:
	@docker compose --env-file $(AITOWN_ENV_FILE) $(if $(wildcard $(AITOWN_IMAGES_ENV_FILE)),--env-file $(AITOWN_IMAGES_ENV_FILE)) \
	  -f hub/compose.yaml --profile init run --rm sandbox-toolchains-init

# ---------------------------------------------------------------------------
# Hub image supply chain (images are built, scanned, signed and attested by
# .github/workflows/hub-images.yml and consumed by digest; see docs/en/hub-stack.md)
# ---------------------------------------------------------------------------
AITOWN_ENV_FILE ?= hub/.env
# Verified, non-secret digests written by `aitown setup hub-images-sync`; they win over $(AITOWN_ENV_FILE).
AITOWN_IMAGES_ENV_FILE ?= /var/lib/aitown/hub-images.env
AITOWN_REPOSITORY ?=
AITOWN_HUB_IMAGES := hermes sandbox-broker sandbox-egress-proxy sandbox-base credential-gateway
COSIGN_OIDC_ISSUER := https://token.actions.githubusercontent.com

# Local development only: build the five self-built Hub images from source (never on the production host).
hub-images-build:
	@docker compose --env-file hub/.env.example -f hub/compose.yaml -f hub/compose.build.yaml --profile init build

# Verify the cosign signature (GitHub OIDC identity of hub-images.yml) and the SLSA provenance attestation of every
# image digest configured in $(AITOWN_IMAGES_ENV_FILE) or else $(AITOWN_ENV_FILE). Requires only cosign (the Hub gets it from Ansible): the provenance
# bundle that hub-images.yml pushes to the registry is checked with `cosign verify-attestation`, which needs no GitHub
# login. When gh is installed AND logged in (a workstation), `gh attestation verify` also checks it against GitHub's
# attestation API; `gh attestation verify` refuses to run without a login, so the Hub never depends on it.
hub-images-verify:
	@test -n "$(AITOWN_REPOSITORY)" || { echo "ERROR: AITOWN_REPOSITORY=<owner>/<repo> is required (repository that built the images)" >&2; exit 1; }
	@command -v cosign >/dev/null || { echo "ERROR: cosign is required (installed on the Hub by the hub_ops Ansible role)" >&2; exit 1; }
	@test -f "$(AITOWN_ENV_FILE)" || { echo "ERROR: $(AITOWN_ENV_FILE) not found (set AITOWN_ENV_FILE)" >&2; exit 1; }
	@set -euo pipefail; \
	val() { \
	  local v=""; \
	  case "$$1" in AITOWN_*_DIGEST) \
	    if [ -r "$(AITOWN_IMAGES_ENV_FILE)" ]; then v="$$(grep -E "^$$1=" "$(AITOWN_IMAGES_ENV_FILE)" | tail -n1 | cut -d= -f2- | tr -d "\"'" || true)"; fi;; \
	  esac; \
	  if [ -n "$$v" ]; then echo "$$v"; else grep -E "^$$1=" "$(AITOWN_ENV_FILE)" | tail -n1 | cut -d= -f2- | tr -d "\"'"; fi; \
	}; \
	prefix="$$(val AITOWN_IMAGE_PREFIX)"; \
	test -n "$$prefix" || { echo "ERROR: AITOWN_IMAGE_PREFIX missing in $(AITOWN_ENV_FILE)" >&2; exit 1; }; \
	identity="^https://github\.com/$(AITOWN_REPOSITORY)/\.github/workflows/hub-images\.yml@refs/(heads/main|tags/v.+)$$"; \
	use_gh=0; if command -v gh >/dev/null && gh auth status >/dev/null 2>&1; then use_gh=1; fi; \
	for img in $(AITOWN_HUB_IMAGES); do \
	  var="AITOWN_$$(echo "$$img" | tr 'a-z-' 'A-Z_')_DIGEST"; \
	  digest="$$(val "$$var")"; \
	  echo "$$digest" | grep -Eq '^sha256:[0-9a-f]{64}$$' || { echo "ERROR: $$var is not a sha256 digest" >&2; exit 1; }; \
	  case "$$digest" in sha256:0000000000000000000000000000000000000000000000000000000000000000) echo "ERROR: $$var is still the placeholder digest" >&2; exit 1;; esac; \
	  ref="$$prefix/aitown-$$img@$$digest"; \
	  echo "==> verifying $$ref"; \
	  cosign verify "$$ref" \
	    --certificate-oidc-issuer "$(COSIGN_OIDC_ISSUER)" \
	    --certificate-identity-regexp "$$identity" >/dev/null; \
	  cosign verify-attestation "$$ref" --type slsaprovenance1 \
	    --certificate-oidc-issuer "$(COSIGN_OIDC_ISSUER)" \
	    --certificate-identity-regexp "$$identity" >/dev/null; \
	  if [ "$$use_gh" = 1 ]; then \
	    gh attestation verify "oci://$$ref" --repo "$(AITOWN_REPOSITORY)" \
	      --signer-workflow "$(AITOWN_REPOSITORY)/.github/workflows/hub-images.yml" >/dev/null; \
	  fi; \
	done; \
	echo "All Hub images verified."

# Pull everything hub/compose.yaml runs (`up` uses --pull never): the verified project digests, then the third-party
# images, which this repository does not sign, by the literal sha256 digest pinned there. Also tags the sandbox base
# under the name the broker allowlists.
hub-images-pull: hub-images-verify
	@set -euo pipefail; \
	val() { \
	  local v=""; \
	  case "$$1" in AITOWN_*_DIGEST) \
	    if [ -r "$(AITOWN_IMAGES_ENV_FILE)" ]; then v="$$(grep -E "^$$1=" "$(AITOWN_IMAGES_ENV_FILE)" | tail -n1 | cut -d= -f2- | tr -d "\"'" || true)"; fi;; \
	  esac; \
	  if [ -n "$$v" ]; then echo "$$v"; else grep -E "^$$1=" "$(AITOWN_ENV_FILE)" | tail -n1 | cut -d= -f2- | tr -d "\"'"; fi; \
	}; \
	prefix="$$(val AITOWN_IMAGE_PREFIX)"; \
	for img in $(AITOWN_HUB_IMAGES); do \
	  var="AITOWN_$$(echo "$$img" | tr 'a-z-' 'A-Z_')_DIGEST"; \
	  docker pull "$$prefix/aitown-$$img@$$(val "$$var")"; \
	done; \
	third_party="$$(sed -nE 's/^[[:space:]]+image:[[:space:]]+([^$$[:space:]]+@sha256:[0-9a-f]{64})[[:space:]]*$$/\1/p' hub/compose.yaml | sort -u)"; \
	test -n "$$third_party" || { echo "ERROR: no digest-pinned third-party image found in hub/compose.yaml" >&2; exit 1; }; \
	for ref in $$third_party; do docker pull "$$ref"; done; \
	alias="$$(val SANDBOX_BASE_IMAGE)"; alias="$${alias:-aitown/sandbox-base:1.0.0}"; \
	docker tag "$$prefix/aitown-sandbox-base@$$(val AITOWN_SANDBOX_BASE_DIGEST)" "$$alias"; \
	echo "Tagged verified sandbox base as $$alias"

# Same scanners as CI (gitleaks history, govulncheck, trivy fs, osv-scanner).
security-scan:
	@REQUIRE_ALL_TOOLS=1 bash scripts/validate.sh scan

# Pin HERMES_AGENT_COMMIT to the release tag in HERMES_AGENT_VERSION (hub/images/hermes/Dockerfile) and regenerate the
# hash-locked hub/images/hermes/requirements.txt (run on a Renovate Hermes PR; see docs/en/hub-stack.md).
hermes-lock:
	@bash hub/images/hermes/lock.sh

# Report pins that lag behind their latest upstream release (security/freshness-exemptions.yaml lists the accepted ones).
freshness:
	@mise x uv -- uv run --with pyyaml python3 scripts/check-freshness.py

# ---------------------------------------------------------------------------
# Day-2 operations (docs/en/runbooks/recovery.md, docs/en/runbooks/upgrades.md)
# Run on the Hub to verify the latest backup in scratch storage.
backup-restore-drill:
	@set -euo pipefail; \
	run=/usr/local/sbin/aitown-hub-restore-drill; \
	[ -x "$$run" ] || run=ansible/roles/hub_ops/files/aitown-hub-restore-drill; \
	if [ "$$(id -u)" -eq 0 ]; then KEEP="$(KEEP)" "$$run"; else sudo env KEEP="$(KEEP)" "$$run"; fi
# ---------------------------------------------------------------------------
# Write the host-derived Hub variables (DOCKER_GID, BROKER_SOCKET_GID) into $(AITOWN_ENV_FILE). `aitown setup --role hub`
# does this automatically; re-run after `aitown secrets apply` replaced the file. Other lines are preserved.
hub-env-sync:
	@set -euo pipefail; \
	f="$(AITOWN_ENV_FILE)"; \
	gid="$$(getent group docker | cut -d: -f3)"; \
	test -n "$$gid" || { echo "ERROR: no docker group on this host (run the hub Ansible role first)" >&2; exit 1; }; \
	[ -f "$$f" ] || { install -m 0600 /dev/null "$$f"; }; \
	broker="$$(grep -E '^BROKER_SOCKET_GID=' "$$f" | tail -n1 | cut -d= -f2- || true)"; broker="$${broker:-10001}"; \
	test "$$broker" != "$$gid" || { echo "ERROR: BROKER_SOCKET_GID must differ from the docker gid ($$gid)" >&2; exit 1; }; \
	tmp="$$(mktemp "$$f.XXXXXX")"; chmod --reference="$$f" "$$tmp"; \
	{ grep -Ev '^(DOCKER_GID|BROKER_SOCKET_GID)=' "$$f" || true; echo "DOCKER_GID=$$gid"; echo "BROKER_SOCKET_GID=$$broker"; } > "$$tmp"; \
	mv "$$tmp" "$$f"; echo "$$f: DOCKER_GID=$$gid BROKER_SOCKET_GID=$$broker"
# ---------------------------------------------------------------------------
# End-to-end tests against the real Hub sandbox path (broker and egress proxy).
# ---------------------------------------------------------------------------
# Needs docker with the `runsc` runtime registered (exits 3 otherwise), outbound internet, ~6 GB RAM.
e2e-hub:
	@bash tests/e2e/hub/run.sh
