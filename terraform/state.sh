#!/usr/bin/env bash
# Run Terraform with a private, age-encrypted state outside the repository.
#
# Usage:
#   TF_STATE_AGE_KEY=~/.config/sops/age/keys.txt \
#     terraform/state.sh plan -var-file ~/.config/aitown/terraform/terraform.tfvars
#
# The encrypted state lives at $TF_STATE_DIR/terraform.tfstate.age and is copied
# after changing runs to $TF_STATE_BACKUP_DIR/terraform.tfstate.age (point that
# at a synced or offline folder for the second copy). While Terraform runs, the
# state is decrypted into a temporary directory on /dev/shm and removed on exit.
# Plan-only commands never rewrite the encrypted state.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
state_dir="${TF_STATE_DIR:-$HOME/.config/aitown/terraform}"
backup_dir="${TF_STATE_BACKUP_DIR:-$HOME/.config/aitown/terraform-backup}"
key_file="${TF_STATE_AGE_KEY:?set TF_STATE_AGE_KEY to the operator age private key file}"

command -v age >/dev/null || { echo "ERROR: age is required" >&2; exit 1; }
command -v age-keygen >/dev/null || { echo "ERROR: age-keygen is required" >&2; exit 1; }
command -v terraform >/dev/null || { echo "ERROR: terraform is required" >&2; exit 1; }
[[ -r "$key_file" ]] || { echo "ERROR: cannot read age key: $key_file" >&2; exit 1; }
recipient="$(age-keygen -y "$key_file")"

umask 077
install -d -m 0700 "$state_dir" "$backup_dir"

state_dev="$(stat -c '%d' "$state_dir" 2>/dev/null || true)"
backup_dev="$(stat -c '%d' "$backup_dir" 2>/dev/null || true)"
if [[ -n "$state_dev" && -n "$backup_dev" && "$state_dev" == "$backup_dev" ]]; then
  echo "WARNING: TF_STATE_BACKUP_DIR ($backup_dir) is on the same filesystem as TF_STATE_DIR ($state_dir); this is not a second copy. Point it at a synced or offline location." >&2
fi

tmpbase="${TF_STATE_TMPDIR:-/dev/shm}"
if [[ ! -d "$tmpbase" || ! -w "$tmpbase" ]]; then
  tmpbase="${TMPDIR:-/tmp}"
fi
work="$(mktemp -d "$tmpbase/aitown-terraform.XXXXXX")"
encrypted="$state_dir/terraform.tfstate.age"
trap 'rm -rf "$work" "$encrypted.tmp"' EXIT

state="$work/terraform.tfstate"
original_hash=""
if [[ -f "$encrypted" ]]; then
  age -d -i "$key_file" "$encrypted" >"$state"
  original_hash="$(sha256sum "$state" | awk '{print $1}')"
fi

read_only=0
case "${1:-}" in
  plan | validate | show | output | graph | providers | version | fmt | console) read_only=1 ;;
  state)
    case "${2:-}" in
      list | show | pull) read_only=1 ;;
    esac
    ;;
esac

cd "$root"
terraform init -reconfigure -backend-config="path=$state" -input=false -lockfile=readonly >/dev/null

set +e
terraform "$@"
status=$?
set -e

if [[ -s "$state" ]]; then
  new_hash="$(sha256sum "$state" | awk '{print $1}')"
  if [[ "$read_only" == 1 || "$new_hash" == "$original_hash" ]]; then
    : # plan-only or unchanged state: do not rewrite the encrypted state or backup
  else
    age -r "$recipient" -o "$encrypted.tmp" "$state"
    chmod 0600 "$encrypted.tmp"
    mv -f "$encrypted.tmp" "$encrypted"
    cp -f "$encrypted" "$backup_dir/terraform.tfstate.age"
  fi
fi
exit "$status"
