#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

REQUIRE_ALL_TOOLS="${REQUIRE_ALL_TOOLS:-0}"

need_or_skip() {
  local bin="$1" path reason=""
  path="$(command -v "$bin" 2>/dev/null || true)"
  if [[ -z "$path" ]]; then
    reason="not installed on host"
  elif [[ "$path" == */shims/* ]] && command -v mise >/dev/null 2>&1 && ! mise which "$bin" >/dev/null 2>&1; then
    # A mise shim exists but no active version resolves for this repo (tool not declared in .mise.toml).
    reason="mise shim has no active version here (declare it in .mise.toml and run: mise install $bin)"
  fi
  if [[ -z "$reason" ]]; then
    return 0
  fi
  if [[ "$REQUIRE_ALL_TOOLS" == "1" ]]; then
    echo "ERROR: required verifier '$bin' is unusable: $reason (REQUIRE_ALL_TOOLS=1)" >&2
    exit 1
  fi
  echo "SKIP: optional verifier '$bin' is unusable: $reason"
  return 1
}

# ---------------------------------------------------------------------------
# Security scanners. CI (.github/workflows/validate.yml) runs exactly these commands through
# `bash scripts/validate.sh scan [tool...]` with REQUIRE_ALL_TOOLS=1, so local and CI stay identical.
# ---------------------------------------------------------------------------
TRIVY_SKIP_DIRS=".git,bin,**/.venv,**/.pytest_cache,**/__pycache__,**/node_modules"

scan_gitleaks() {
  # Full git history (not just the working tree).
  gitleaks git --no-banner --redact --exit-code 1 "$ROOT_DIR"
}
scan_govulncheck() {
  if command -v mise >/dev/null 2>&1; then
    mise x go -- govulncheck ./...
  else
    govulncheck ./...
  fi
}
scan_trivy() {
  trivy fs --scanners vuln,secret,misconfig --severity HIGH,CRITICAL \
    --ignorefile .trivyignore.yaml --skip-dirs "$TRIVY_SKIP_DIRS" --exit-code 1 --quiet "$ROOT_DIR"
}
scan_osv_scanner() {
  osv-scanner scan source --lockfile go.mod --lockfile nodes/bright/images/sandbox-base/tools/go.mod \
    --lockfile web/dashboard/package-lock.json
}

run_scan() {
  local tool="$1" fn="$2"
  need_or_skip "$tool" || return 0
  echo "--> $tool"
  "$fn"
}

run_scanners() {
  local selected=("$@")
  if [[ ${#selected[@]} -eq 0 ]]; then
    selected=(gitleaks govulncheck trivy osv-scanner)
  fi
  local t
  for t in "${selected[@]}"; do
    case "$t" in
      gitleaks) run_scan gitleaks scan_gitleaks ;;
      govulncheck) run_scan govulncheck scan_govulncheck ;;
      trivy) run_scan trivy scan_trivy ;;
      osv-scanner) run_scan osv-scanner scan_osv_scanner ;;
      *) echo "ERROR: unknown scanner '$t' (gitleaks govulncheck trivy osv-scanner)" >&2; exit 2 ;;
    esac
  done
}

if [[ "${1:-}" == "scan" ]]; then
  shift
  run_scanners "$@"
  echo "SECURITY SCANS COMPLETED SUCCESSFULLY."
  exit 0
fi

echo "==> 1/7 Terraform fmt + init + validate + tests"
# Check source formatting independently of private, ignored operator inputs.
validate_terraform() (
  cd "$ROOT_DIR/terraform"
  local -a tf=(terraform)
  if command -v mise >/dev/null 2>&1; then tf=(mise x terraform -- terraform); fi
  local file
  while IFS= read -r -d '' file; do
    "${tf[@]}" fmt -check "$file"
  done < <(find . -name .terraform -prune -o -type f \( -name '*.tf' -o -name '*.tftest.hcl' \) -print0)
  "${tf[@]}" init -backend=false -input=false -lockfile=readonly >/dev/null
  "${tf[@]}" validate
  "${tf[@]}" test -no-color
  python3 tests/policy_test.py
  python3 tests/reinstall_test.py
  python3 tests/state_test.py
  python3 tests/tokens_test.py
)
if command -v mise >/dev/null 2>&1 || need_or_skip terraform; then
  validate_terraform
fi

echo "==> 2/7 Ansible syntax check (Bright)"
if command -v mise >/dev/null 2>&1; then
  (cd nodes/bright/ansible && mise x ansible-core -- ansible-playbook --syntax-check -i inventory.example.yml playbook.yml)
  (cd nodes/handover/ansible && mise x ansible-core -- ansible-playbook --syntax-check -i inventory.example.yml playbook.yml)
elif need_or_skip ansible-playbook; then
  (cd nodes/bright/ansible && ansible-playbook --syntax-check -i inventory.example.yml playbook.yml)
  (cd nodes/handover/ansible && ansible-playbook --syntax-check -i inventory.example.yml playbook.yml)
fi

echo "==> 3/7 Docker Compose Bright validation"
if need_or_skip docker; then
  docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml config --quiet
  docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml config --quiet
fi

echo "==> 4/7 Go CLI + sandbox-broker + egress-proxy + credential-gateway vet, race tests and build"
make cli-test cli-build broker-build egress-proxy-build credential-gateway-build
# The images copy each internal package by name, so a new import compiles here but not in the image build.
for dockerfile in nodes/bright/images/*/Dockerfile; do
  image="$(basename "$(dirname "$dockerfile")")"
  [[ -d "cmd/$image" ]] || continue
  deps="$(go list -deps "./cmd/$image")"
  while IFS= read -r pkg; do
    grep -qE "^COPY $pkg(/| )" "$dockerfile" || { echo "ERROR: $dockerfile does not copy $pkg" >&2; exit 1; }
  done < <(sed -n 's|^github.com/daviholandas/riseon.aitown/\(internal/[^/]*\).*|\1|p' <<<"$deps" | sort -u)
done

echo "==> 5/7 Bilingual EN/PT-BR documentation parity check"
diff -u <(cd docs/en && find . -type f | sort) <(cd docs/pt-BR && find . -type f | sort)
echo "Documentation EN/PT-BR file tree parity verified."

echo "==> 6/7 Project kit and factory tests"
if need_or_skip uv; then
  uv run --no-project --script factory/tests/validate_factory.py
  make hermes-test
fi
if need_or_skip node; then
  make dashboard-test
  node --test web/dashboard/dev/test-projects-browser.mjs web/dashboard/dev/test-prepare-browser.mjs
  (cd watchdog/worker && npm ci --no-audit --no-fund && npm test && npm run check)
fi
if command -v mise >/dev/null 2>&1; then mise x python -- python3 -I project-kit/tests/approved_delivery.py; else python3 -I project-kit/tests/approved_delivery.py; fi
if need_or_skip uv && need_or_skip mise && need_or_skip docker; then
  uv run --no-project python project-kit/tests/examples.py
fi
if need_or_skip docker; then
  bash project-kit/tests/sast.sh
fi

echo "==> 7/7 Optional CI linters & security scanners (gitleaks history, govulncheck, trivy fs,, osv-scanner)"
if need_or_skip ansible-lint; then
  # ansible-core 2.22 prints "[DEPRECATION WARNING]: oneline/tree has been deprecated" for its own bundled callback plugins
  # whenever ansible-lint runs `ansible-config dump` (upstream noise; our ansible.cfg uses neither). Scoped to this one
  # command; ansible-lint rules still flag deprecated content in our playbooks. Remove when ansible-core 2.23 drops them.
  ANSIBLE_DEPRECATION_WARNINGS=false ANSIBLE_ROLES_PATH=ansible/roles ansible-lint nodes/bright/ansible/playbook.yml
  (cd nodes/handover/ansible && ANSIBLE_DEPRECATION_WARNINGS=false ansible-lint -c "$ROOT_DIR/.ansible-lint" playbook.yml)
fi
if need_or_skip yamllint; then
  yamllint -c .yamllint.yml nodes/bright/ ansible/ factory/config/ security/ secrets/examples/ project-kit/workflows/ nodes/
fi
if need_or_skip shellcheck; then
  shellcheck bootstrap/install-vps-tools.sh nodes/bright/images/hermes/entrypoint.sh scripts/validate.sh \
    terraform/state.sh terraform/reinstall-vps.sh watchdog/worker/deploy.sh
  shellcheck -x -P SCRIPTDIR nodes/handover/backup/aitown-handover-backup nodes/handover/tests/*.sh
fi
run_scanners

echo "ALL VALIDATION CHECKS COMPLETED SUCCESSFULLY."
