#!/usr/bin/env bash
# Run Terraform with a private, age-encrypted state outside the repository.
#
# Usage:
#   TF_STATE_AGE_KEY=~/.config/sops/age/keys.txt \
#     terraform/state.sh plan -var-file ~/.config/aitown/terraform/terraform.tfvars
#
# The encrypted state lives at $TF_STATE_DIR/terraform.tfstate.age and is copied
# after every run to $TF_STATE_BACKUP_DIR/terraform.tfstate.age (point that at a
# synced or offline folder for the second copy). While Terraform runs, the state
# is decrypted into a temporary directory on /dev/shm and removed on exit.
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

tmpbase="${TF_STATE_TMPDIR:-/dev/shm}"
if [[ ! -d "$tmpbase" || ! -w "$tmpbase" ]]; then
  tmpbase="${TMPDIR:-/tmp}"
fi
work="$(mktemp -d "$tmpbase/aitown-terraform.XXXXXX")"
trap 'rm -rf "$work"' EXIT

state="$work/terraform.tfstate"
encrypted="$state_dir/terraform.tfstate.age"

if [[ -f "$encrypted" ]]; then
  age -d -i "$key_file" "$encrypted" >"$state"
fi

cd "$root"
terraform init -reconfigure -backend-config="path=$state" -input=false -lockfile=readonly >/dev/null

set +e
terraform "$@"
status=$?
set -e

if [[ -s "$state" ]]; then
  age -r "$recipient" -o "$encrypted.tmp" "$state"
  chmod 0600 "$encrypted.tmp"
  mv -f "$encrypted.tmp" "$encrypted"
  cp -f "$encrypted" "$backup_dir/terraform.tfstate.age"
fi
exit "$status"
