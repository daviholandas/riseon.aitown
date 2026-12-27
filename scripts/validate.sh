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
# kubeconform: CRD schemas come from the datree CRDs-catalog, pinned to a commit.
CRDS_CATALOG_REF="b47880ea17febcd167ee477066b2dee882a5c37a"
CRDS_SCHEMA_LOCATION="https://raw.githubusercontent.com/datreeio/CRDs-catalog/${CRDS_CATALOG_REF}/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
# The former SecurityPolicy skip is gone: public security headers are enforced natively by ClientTrafficPolicy/public-tls-policy (`headers.lateResponseHeaders`).
# Set KUBECONFORM_SKIP only for an explicitly tracked defect. The seccomp JSON profile is not a manifest.
KUBECONFORM_SKIP="${KUBECONFORM_SKIP:-}"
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
scan_kubeconform() {
  kubeconform -summary -strict -ignore-missing-schemas -skip "$KUBECONFORM_SKIP" \
    -ignore-filename-pattern 'seccomp/.*\.json$' \
    -schema-location default -schema-location "$CRDS_SCHEMA_LOCATION" spoke/
}
scan_osv_scanner() {
  osv-scanner scan source --lockfile go.mod --lockfile hub/images/sandbox-base/tools/go.mod --lockfile factory/uv.lock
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
    selected=(gitleaks govulncheck trivy kubeconform osv-scanner)
  fi
  local t
  for t in "${selected[@]}"; do
    case "$t" in
      gitleaks) run_scan gitleaks scan_gitleaks ;;
      govulncheck) run_scan govulncheck scan_govulncheck ;;
      trivy) run_scan trivy scan_trivy ;;
      kubeconform) run_scan kubeconform scan_kubeconform ;;
      osv-scanner) run_scan osv-scanner scan_osv_scanner ;;
      *) echo "ERROR: unknown scanner '$t' (gitleaks govulncheck trivy kubeconform osv-scanner)" >&2; exit 2 ;;
    esac
  done
}

if [[ "${1:-}" == "scan" ]]; then
  shift
  run_scanners "$@"
  echo "SECURITY SCANS COMPLETED SUCCESSFULLY."
  exit 0
fi

echo "==> 1/7 Terraform fmt + init + validate"
# Check source formatting independently of private, ignored operator inputs.
validate_terraform() (
  cd "$ROOT_DIR/terraform"
  local -a tf=(terraform)
  if command -v mise >/dev/null 2>&1; then tf=(mise x terraform -- terraform); fi
  local file
  while IFS= read -r -d '' file; do
    "${tf[@]}" fmt -check "$file"
  done < <(find . -name .terraform -prune -o -type f -name '*.tf' -print0)
  "${tf[@]}" init -backend=false -input=false -lockfile=readonly >/dev/null
  "${tf[@]}" validate
)
if command -v mise >/dev/null 2>&1 || need_or_skip terraform; then
  validate_terraform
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

echo "==> 4/7 Go CLI + sandbox-broker + egress-proxy + credential-gateway vet, race tests, build & static audit"
make cli-test cli-build broker-build egress-proxy-build credential-gateway-build
./bin/aitown security audit --static --repo "$ROOT_DIR" --json >/dev/null
echo "Static audit passed."

echo "==> 5/7 Absorbed Software Factory pytest suite"
make factory-test

echo "==> 6/7 Bilingual EN/PT-BR documentation parity check"
diff -u <(cd docs/en && find . -type f | sort) <(cd docs/pt-BR && find . -type f | sort)
echo "Documentation EN/PT-BR file tree parity verified."

echo "==> 7/7 Optional CI linters & security scanners (gitleaks history, govulncheck, trivy fs, kubeconform, osv-scanner)"
if need_or_skip ansible-lint; then
  # ansible-core 2.22 prints "[DEPRECATION WARNING]: oneline/tree has been deprecated" for its own bundled callback plugins
  # whenever ansible-lint runs `ansible-config dump` (upstream noise; our ansible.cfg uses neither). Scoped to this one
  # command; ansible-lint rules still flag deprecated content in our playbooks. Remove when ansible-core 2.23 drops them.
  ANSIBLE_DEPRECATION_WARNINGS=false ansible-lint ansible/hub.yml ansible/spoke.yml
fi
if need_or_skip yamllint; then
  yamllint -c .yamllint.yml hub/ spoke/ factory/config/ security/
fi
if need_or_skip shellcheck; then
  shellcheck bootstrap/install-vps-tools.sh hub/images/hermes/entrypoint.sh scripts/validate.sh internal/security/lockdown.sh internal/security/worker_proof.sh ansible/roles/hub_ops/files/aitown-hk-inspect ansible/roles/hub_ops/files/aitown-hk-apply ansible/roles/hub_ops/files/aitown-housekeeper-shell ansible/roles/hub_ops/files/aitown-hk-pre-push
fi
run_scanners

echo "ALL VALIDATION CHECKS COMPLETED SUCCESSFULLY."
