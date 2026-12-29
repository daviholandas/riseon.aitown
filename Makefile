.PHONY: e2e-bright preflight validate cli-build cli-test cli-install broker-build egress-proxy-build credential-gateway-build test bootstrap-vps-tools setup-bright-plan setup-bright secrets-apply provision host-key-trust bright-toolchains-sync bright-images-build bright-images-verify bright-images-pull security-scan hermes-lock bright-env-sync backup-restore-drill freshness

SHELL := /bin/bash

APPROVE_PLAN ?=
TARGET ?= bright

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

setup-bright-plan:
	@aitown setup --role bright --dry-run --json

setup-bright:
	@test -n "$(APPROVE_PLAN)" || { echo "ERROR: APPROVE_PLAN=<hash> is required (run: sudo aitown setup --role bright --dry-run --json)" >&2; exit 1; }
	@aitown setup --role bright --approve-plan "$(APPROVE_PLAN)" --json

provision: cli-build
	@./bin/aitown provision --target "$(TARGET)" --approve-plan "$(APPROVE_PLAN)"

secrets-apply: cli-build
	@./bin/aitown secrets apply --target "$(TARGET)" --json

host-key-trust: cli-build
	@test -n "$(HOST)" || { echo "ERROR: HOST=<ip-or-dns> is required" >&2; exit 1; }
	@test -n "$(FINGERPRINT)" || { echo "ERROR: FINGERPRINT=SHA256:... is required" >&2; exit 1; }
	@./bin/aitown provision host-key trust --host "$(HOST)" --fingerprint "$(FINGERPRINT)"

bright-toolchains-sync:
	@docker compose --env-file $(AITOWN_ENV_FILE) $(if $(wildcard $(AITOWN_IMAGES_ENV_FILE)),--env-file $(AITOWN_IMAGES_ENV_FILE)) \
	  -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml --profile init run --rm sandbox-toolchains-init

# ---------------------------------------------------------------------------
# Bright image supply chain (images are built, scanned, signed and attested by
# .github/workflows/bright-images.yml and consumed by digest; see docs/en/bright-stack.md)
# ---------------------------------------------------------------------------
AITOWN_ENV_FILE ?= nodes/bright/.env
# Verified, non-secret digests written by `aitown setup bright-images-sync`; they win over $(AITOWN_ENV_FILE).
AITOWN_IMAGES_ENV_FILE ?= /var/lib/aitown/bright-images.env
AITOWN_REPOSITORY ?=
AITOWN_BRIGHT_IMAGES := hermes sandbox-broker sandbox-egress-proxy sandbox-base credential-gateway
COSIGN_OIDC_ISSUER := https://token.actions.githubusercontent.com

# Local development only: build the five self-built Bright images from source (never on the production host).
bright-images-build:
	@docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml -f nodes/bright/compose.build.yaml --profile init build

# Verify the cosign signature (GitHub OIDC identity of bright-images.yml) and the SLSA provenance attestation of every
# image digest configured in $(AITOWN_IMAGES_ENV_FILE) or else $(AITOWN_ENV_FILE). Requires only cosign (the Bright gets it from Ansible): the provenance
# bundle that bright-images.yml pushes to the registry is checked with `cosign verify-attestation`, which needs no GitHub
# login. When gh is installed AND logged in (a workstation), `gh attestation verify` also checks it against GitHub's
# attestation API; `gh attestation verify` refuses to run without a login, so the Bright never depends on it.
bright-images-verify:
	@test -n "$(AITOWN_REPOSITORY)" || { echo "ERROR: AITOWN_REPOSITORY=<owner>/<repo> is required (repository that built the images)" >&2; exit 1; }
	@command -v cosign >/dev/null || { echo "ERROR: cosign is required (installed on the Bright by the bright_ops Ansible role)" >&2; exit 1; }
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
	identity="^https://github\.com/$(AITOWN_REPOSITORY)/\.github/workflows/bright-images\.yml@refs/(heads/main|tags/v.+)$$"; \
	use_gh=0; if command -v gh >/dev/null && gh auth status >/dev/null 2>&1; then use_gh=1; fi; \
	for img in $(AITOWN_BRIGHT_IMAGES); do \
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
	      --signer-workflow "$(AITOWN_REPOSITORY)/.github/workflows/bright-images.yml" >/dev/null; \
	  fi; \
	done; \
	echo "All Bright images verified."

# Pull everything the two Bright compose files run (`up` uses --pull never): the verified project digests, then the third-party
# images, which this repository does not sign, by the literal sha256 digest pinned there. Also tags the sandbox base
# under the name the broker allowlists.
bright-images-pull: bright-images-verify
	@set -euo pipefail; \
	val() { \
	  local v=""; \
	  case "$$1" in AITOWN_*_DIGEST) \
	    if [ -r "$(AITOWN_IMAGES_ENV_FILE)" ]; then v="$$(grep -E "^$$1=" "$(AITOWN_IMAGES_ENV_FILE)" | tail -n1 | cut -d= -f2- | tr -d "\"'" || true)"; fi;; \
	  esac; \
	  if [ -n "$$v" ]; then echo "$$v"; else grep -E "^$$1=" "$(AITOWN_ENV_FILE)" | tail -n1 | cut -d= -f2- | tr -d "\"'"; fi; \
	}; \
	prefix="$$(val AITOWN_IMAGE_PREFIX)"; \
	for img in $(AITOWN_BRIGHT_IMAGES); do \
	  var="AITOWN_$$(echo "$$img" | tr 'a-z-' 'A-Z_')_DIGEST"; \
	  docker pull "$$prefix/aitown-$$img@$$(val "$$var")"; \
	done; \
	third_party="$$(sed -nE 's/^[[:space:]]+image:[[:space:]]+([^$$[:space:]]+@sha256:[0-9a-f]{64})[[:space:]]*$$/\1/p' nodes/bright/compose.yaml nodes/bright/compose.factory.yaml | sort -u)"; \
	test -n "$$third_party" || { echo "ERROR: no digest-pinned third-party image found in nodes/bright/compose*.yaml" >&2; exit 1; }; \
	for ref in $$third_party; do docker pull "$$ref"; done; \
	alias="$$(val SANDBOX_BASE_IMAGE)"; alias="$${alias:-aitown/sandbox-base:1.0.0}"; \
	docker tag "$$prefix/aitown-sandbox-base@$$(val AITOWN_SANDBOX_BASE_DIGEST)" "$$alias"; \
	echo "Tagged verified sandbox base as $$alias"

# Same scanners as CI (gitleaks history, govulncheck, trivy fs, osv-scanner).
security-scan:
	@REQUIRE_ALL_TOOLS=1 bash scripts/validate.sh scan

# Pin HERMES_AGENT_COMMIT to the release tag in HERMES_AGENT_VERSION (nodes/bright/images/hermes/Dockerfile) and regenerate the
# hash-locked nodes/bright/images/hermes/requirements.txt (run on a Renovate Hermes PR; see docs/en/bright-stack.md).
hermes-lock:
	@bash nodes/bright/images/hermes/lock.sh

# Report pins that lag behind their latest upstream release (security/freshness-exemptions.yaml lists the accepted ones).
freshness:
	@mise x uv -- uv run --with pyyaml python3 scripts/check-freshness.py

# ---------------------------------------------------------------------------
# Day-2 operations (docs/en/runbooks/recovery.md, docs/en/runbooks/upgrades.md)
# Run on the Bright to verify the latest backup in scratch storage.
backup-restore-drill:
	@set -euo pipefail; \
	run=/usr/local/sbin/aitown-bright-restore-drill; \
	[ -x "$$run" ] || run=ansible/roles/bright_ops/files/aitown-bright-restore-drill; \
	if [ "$$(id -u)" -eq 0 ]; then KEEP="$(KEEP)" "$$run"; else sudo env KEEP="$(KEEP)" "$$run"; fi
# ---------------------------------------------------------------------------
# Write the host-derived Bright variables (DOCKER_GID, BROKER_SOCKET_GID) into $(AITOWN_ENV_FILE). `aitown setup --role bright`
# does this automatically; re-run after `aitown secrets apply` replaced the file. Other lines are preserved.
bright-env-sync:
	@set -euo pipefail; \
	f="$(AITOWN_ENV_FILE)"; \
	gid="$$(getent group docker | cut -d: -f3)"; \
	test -n "$$gid" || { echo "ERROR: no docker group on this host (run the bright Ansible role first)" >&2; exit 1; }; \
	[ -f "$$f" ] || { install -m 0600 /dev/null "$$f"; }; \
	broker="$$(grep -E '^BROKER_SOCKET_GID=' "$$f" | tail -n1 | cut -d= -f2- || true)"; broker="$${broker:-10001}"; \
	test "$$broker" != "$$gid" || { echo "ERROR: BROKER_SOCKET_GID must differ from the docker gid ($$gid)" >&2; exit 1; }; \
	tmp="$$(mktemp "$$f.XXXXXX")"; chmod --reference="$$f" "$$tmp"; \
	{ grep -Ev '^(DOCKER_GID|BROKER_SOCKET_GID)=' "$$f" || true; echo "DOCKER_GID=$$gid"; echo "BROKER_SOCKET_GID=$$broker"; } > "$$tmp"; \
	mv "$$tmp" "$$f"; echo "$$f: DOCKER_GID=$$gid BROKER_SOCKET_GID=$$broker"
# ---------------------------------------------------------------------------
# End-to-end tests against the real Bright sandbox path (broker and egress proxy).
# ---------------------------------------------------------------------------
# Needs docker with the `runsc` runtime registered (exits 3 otherwise), outbound internet, ~6 GB RAM.
e2e-bright:
	@bash tests/e2e/bright/run.sh
