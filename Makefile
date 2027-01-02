.PHONY: e2e-bright validate cli-build cli-test cli-install broker-build egress-proxy-build credential-gateway-build test bootstrap-vps-tools host-key-trust bright-images-build bright-images-verify bright-images-pull agent-images-build security-scan hermes-lock backup-restore-drill freshness

SHELL := /bin/bash

cli-build:
	@mise x go -- go build -o bin/aitown ./cmd/aitown

broker-build:
	@mise x go -- go build -o bin/sandbox-broker ./cmd/sandbox-broker

egress-proxy-build:
	@mise x go -- go build -o bin/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

credential-gateway-build:
	@mise x go -- go build -o bin/credential-gateway ./cmd/credential-gateway

cli-test:
	@mise x go sops age -- bash -c "CGO_ENABLED=1 go vet ./... && bash scripts/test-race.sh"

cli-install:
	@MISE_AUTO_INSTALL=false mise x go -- go install ./cmd/aitown

test: cli-test

validate:
	@bash scripts/validate.sh

bootstrap-vps-tools:
	@bash bootstrap/install-vps-tools.sh

host-key-trust: cli-build
	@test -n "$(HOST)" || { echo "ERROR: HOST=<ip-or-dns> is required" >&2; exit 1; }
	@test -n "$(FINGERPRINT)" || { echo "ERROR: FINGERPRINT=SHA256:... is required" >&2; exit 1; }
	@./bin/aitown provision host-key trust --host "$(HOST)" --fingerprint "$(FINGERPRINT)"

# ---------------------------------------------------------------------------
# Bright image supply chain (images are built, scanned, signed and attested by
# .github/workflows/bright-images.yml and consumed by digest; see docs/en/bright-stack.md)
# ---------------------------------------------------------------------------
AITOWN_ENV_FILE ?= nodes/bright/.env
AITOWN_REPOSITORY ?=
AITOWN_IMAGES_REVISION ?=
AITOWN_BRIGHT_IMAGES := hermes sandbox-broker sandbox-egress-proxy sandbox-base credential-gateway dispatcher
# The agent images (nodes/bright/compose.agents.yaml): their digests exist in .env only when bright_agents_enabled
# is true, so this target verifies them when present and skips them otherwise.
AITOWN_AGENT_IMAGES := agent-runtime agent-claude agent-codex agent-pi agent-agy

# Local development only: build the sandbox and Hermes images from source (never on the production host).
bright-images-build:
	@docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml -f nodes/bright/compose.build.yaml --profile init build

# Local development only: build the five agent images from source (never on the production host). They need
# cmd/agent-runtime and cmd/agent-host, written by their own work: a tree without them stops here.
agent-images-build:
	@for img in $(AITOWN_AGENT_IMAGES); do \
	  docker build -f nodes/bright/images/$$img/Dockerfile -t aitown/$$img:dev . || exit 1; \
	done

# Verify the operator key's signature and source provenance for every configured digest.
bright-images-verify:
	@test -f "$(AITOWN_ENV_FILE)" || { echo "ERROR: $(AITOWN_ENV_FILE) not found (set AITOWN_ENV_FILE)" >&2; exit 1; }
	@set -euo pipefail; \
	prefix="$$(sed -n 's/^AITOWN_IMAGE_PREFIX=//p' "$(AITOWN_ENV_FILE)")"; \
	repository="$(AITOWN_REPOSITORY)"; \
	revision="$(AITOWN_IMAGES_REVISION)"; \
	test -n "$$prefix"; \
	repository="$${repository:-$$(sed -n 's/^AITOWN_REPOSITORY=//p' "$(AITOWN_ENV_FILE)")}"; \
	revision="$${revision:-$$(sed -n 's/^AITOWN_IMAGES_REVISION=//p' "$(AITOWN_ENV_FILE)")}"; \
	for img in $(AITOWN_BRIGHT_IMAGES) $(AITOWN_AGENT_IMAGES); do \
	  var="AITOWN_$$(echo "$$img" | tr 'a-z-' 'A-Z_')_DIGEST"; \
	  digest="$$(sed -n "s/^$$var=//p" "$(AITOWN_ENV_FILE)")"; \
	  if [ -z "$$digest" ] && echo " $(AITOWN_AGENT_IMAGES) " | grep -q " $$img "; then \
	    echo "skip aitown-$$img: $$var is not set (agents disabled)"; continue; \
	  fi; \
	  python3 scripts/verify-bright-image.py "$$repository" "$$revision" "$$prefix/aitown-$$img@$$digest"; \
	done

# Production installations pull through Ansible. This target prefetches the same references for manual checks.
bright-images-pull: bright-images-verify
	@docker compose --env-file $(AITOWN_ENV_FILE) -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml \
	  --profile init --profile backup pull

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
# End-to-end tests against the real Bright sandbox path (broker and egress proxy).
# ---------------------------------------------------------------------------
# Needs docker with the `runsc` runtime registered (exits 3 otherwise), outbound internet, ~6 GB RAM.
e2e-bright:
	@bash tests/e2e/bright/run.sh

.PHONY: hermes-test dashboard-build dashboard-test
hermes-test: ## Runner, run history and model selection of the Hermes image (needs uv)
	uv run --no-project --with pyyaml==6.0.3 python nodes/bright/images/hermes/test_model_control.py
	python3 nodes/bright/images/hermes/test_run_trace.py
	python3 nodes/bright/images/hermes/test_dispatcher_runner.py
	python3 -I factory/tests/sandbox_plugin_test.py
	python3 -m unittest factory.telegram.test_plugin

# The Node version is the one of .mise.toml: from the PATH (mise shims, CI) or else through mise.
NPM ?= $(if $(shell command -v npm 2>/dev/null),npm,mise x -- npm)
DASHBOARD := web/dashboard

# npm writes this file on install, so the packages are installed again only when the manifest or the lock changed.
$(DASHBOARD)/node_modules/.package-lock.json: $(DASHBOARD)/package.json $(DASHBOARD)/package-lock.json
	cd $(DASHBOARD) && $(NPM) ci --ignore-scripts --no-audit --no-fund
	@touch $@

dashboard-build: $(DASHBOARD)/node_modules/.package-lock.json ## Type-check and build the dashboard into web/dashboard/dist
	cd $(DASHBOARD) && $(NPM) run typecheck && $(NPM) run build

dashboard-test: dashboard-build ## Dashboard unit and headless Chrome tests (needs node and Chrome)
	node --test web/dashboard/dev/test-unit.mjs
	node --test web/dashboard/dev/test-browser.mjs
	node --test web/dashboard/dev/test-shell-browser.mjs
	node --test web/dashboard/dev/test-home-browser.mjs
	node --test web/dashboard/dev/test-board-browser.mjs
	node --test web/dashboard/dev/test-task-browser.mjs
	node --test web/dashboard/dev/test-task-runs-browser.mjs
	node --test web/dashboard/dev/test-task-actions-browser.mjs
	node --test web/dashboard/dev/test-task-team-browser.mjs
	node --test web/dashboard/dev/test-agents-browser.mjs
	node --test web/dashboard/dev/test-projects-browser.mjs
	node --test web/dashboard/dev/test-prepare-browser.mjs
	node --test web/dashboard/dev/test-metrics-browser.mjs
	node --test web/dashboard/dev/test-health-browser.mjs
	node --test web/dashboard/dev/test-dialogs-browser.mjs
