.PHONY: preflight validate cli-build cli-test cli-install broker-build egress-proxy-build factory-test test security-static lockdown-ssh bootstrap-vps-tools setup-hub-plan setup-hub setup-spoke-plan setup-spoke secrets-apply smoke provision host-key-trust hub-toolchains-sync

SHELL := /bin/bash

APPROVE_PLAN ?=
TARGET ?= all

cli-build:
	@mise x go -- go build -o bin/aitown ./cmd/aitown

broker-build:
	@mise x go -- go build -o bin/sandbox-broker ./cmd/sandbox-broker

egress-proxy-build:
	@mise x go -- go build -o bin/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

cli-test:
	@mise x go -- bash -c "go vet ./... && go test -race ./..."

cli-install:
	@MISE_AUTO_INSTALL=false mise x go -- go install ./cmd/aitown

factory-test:
	@if [ -x factory/.venv/bin/python ]; then factory/.venv/bin/python -m pytest factory/tests -v; else python3 -m pytest factory/tests -v || /usr/bin/python3 -m pytest factory/tests -v; fi

test: cli-test factory-test

validate:
	@bash scripts/validate.sh

security-static: cli-build
	@./bin/aitown security audit --static --json

lockdown-ssh: cli-build
	@./bin/aitown security lockdown-ssh --target "$(TARGET)"

preflight: cli-build
	@./bin/aitown preflight

bootstrap-vps-tools:
	@bash bootstrap/install-vps-tools.sh

setup-hub-plan:
	@aitown setup --role hub --dry-run --json

setup-hub:
	@test -n "$(APPROVE_PLAN)" || { echo "ERROR: APPROVE_PLAN=<hash> is required (run: sudo aitown setup --role hub --dry-run --json)" >&2; exit 1; }
	@aitown setup --role hub --approve-plan "$(APPROVE_PLAN)" --json

setup-spoke-plan:
	@aitown setup --role spoke --dry-run --json

setup-spoke:
	@test -n "$(APPROVE_PLAN)" || { echo "ERROR: APPROVE_PLAN=<hash> is required (run: sudo aitown setup --role spoke --dry-run --json)" >&2; exit 1; }
	@aitown setup --role spoke --approve-plan "$(APPROVE_PLAN)" --json

provision: cli-build
	@./bin/aitown provision --target "$(TARGET)" --approve-plan "$(APPROVE_PLAN)"

secrets-apply: cli-build
	@./bin/aitown secrets apply --target "$(TARGET)" --json

smoke: cli-build
	@./bin/aitown smoke --json

host-key-trust: cli-build
	@test -n "$(HOST)" || { echo "ERROR: HOST=<ip-or-dns> is required" >&2; exit 1; }
	@test -n "$(FINGERPRINT)" || { echo "ERROR: FINGERPRINT=SHA256:... is required" >&2; exit 1; }
	@./bin/aitown host-key trust --host "$(HOST)" --fingerprint "$(FINGERPRINT)"

hub-toolchains-sync:
	@docker compose -f hub/compose.yaml --profile init run --rm sandbox-toolchains-init
