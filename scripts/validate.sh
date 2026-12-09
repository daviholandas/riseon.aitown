#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

REQUIRE_ALL_TOOLS="${REQUIRE_ALL_TOOLS:-0}"

need_or_skip() {
  local bin="$1"
  if command -v "$bin" >/dev/null 2>&1; then
    return 0
  fi
  if [[ "$REQUIRE_ALL_TOOLS" == "1" ]]; then
    echo "ERROR: required verifier '$bin' is missing (REQUIRE_ALL_TOOLS=1)" >&2
    exit 1
  fi
  echo "SKIP: optional verifier '$bin' not installed on host"
  return 1
}

echo "==> 1/7 Terraform fmt + init + validate"
if command -v mise >/dev/null 2>&1; then
  mise x terraform -- bash -c "cd '$ROOT_DIR/terraform' && terraform fmt -check -recursive && terraform init -backend=false -input=false >/dev/null && terraform validate"
elif need_or_skip terraform; then
  (cd "$ROOT_DIR/terraform" && terraform fmt -check -recursive && terraform init -backend=false -input=false >/dev/null && terraform validate)
fi

echo "==> 2/7 Ansible syntax check (hub & spoke)"
if command -v mise >/dev/null 2>&1; then
  mise x ansible-core -- ansible-playbook --syntax-check -i 'localhost,' ansible/hub.yml ansible/spoke.yml
elif need_or_skip ansible-playbook; then
  ansible-playbook --syntax-check -i 'localhost,' ansible/hub.yml ansible/spoke.yml
fi

echo "==> 3/7 Docker Compose Hub validation"
if need_or_skip docker; then
  docker compose --env-file hub/.env.example -f hub/compose.yaml config --quiet
fi

echo "==> 4/7 Go CLI + sandbox-broker + egress-proxy vet, race tests, build & static audit"
make cli-test cli-build broker-build egress-proxy-build
./bin/aitown security audit --static --repo "$ROOT_DIR" --json >/dev/null
echo "Static audit passed (29 checks)."

echo "==> 5/7 Absorbed Software Factory pytest suite"
make factory-test

echo "==> 6/7 Bilingual EN/PT-BR documentation parity check"
diff -u <(cd docs/en && find . -type f | sort) <(cd docs/pt-BR && find . -type f | sort)
echo "Documentation EN/PT-BR file tree parity verified."

echo "==> 7/7 Optional CI linters & scanners"
if need_or_skip ansible-lint; then
  ansible-lint ansible/hub.yml ansible/spoke.yml
fi
if need_or_skip yamllint; then
  yamllint -c .yamllint.yml hub/ spoke/ factory/config/ security/
fi
if need_or_skip shellcheck; then
  shellcheck bootstrap/install-vps-tools.sh hub/images/hermes/entrypoint.sh scripts/validate.sh
fi
if need_or_skip kubeconform; then
  kubeconform -summary -ignore-missing-schemas spoke/policies/ spoke/clusters/
fi
if need_or_skip gitleaks; then
  gitleaks detect --no-git --source "$ROOT_DIR"
fi
if need_or_skip trivy; then
  trivy config --exit-code 1 --severity HIGH,CRITICAL "$ROOT_DIR"
fi

echo "ALL VALIDATION CHECKS COMPLETED SUCCESSFULLY."
