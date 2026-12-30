#!/usr/bin/env bash
set -euo pipefail

kit="$(cd "$(dirname "$0")/.." && pwd -P)"
fixture="$(mktemp -d)"
trap 'rm -rf "$fixture"' EXIT
mkdir "$fixture/source"

printf '%s\n' 'class Sample { int Add(int a, int b) => a + b; }' > "$fixture/source/Sample.cs"
bash "$kit/security/sast.sh" "$fixture/source"

printf '%s\n' \
    'using System.Security.Cryptography;' \
    'class Sample { void Check() { DES.Create(); } }' > "$fixture/source/Sample.cs"
status=0
bash "$kit/security/sast.sh" "$fixture/source" > "$fixture/result" 2>&1 || status=$?
cat "$fixture/result"
[[ "$status" == 1 ]]
grep -q 'use_deprecated_cipher_algorithm' "$fixture/result"
printf 'C# finding rejected with scanner exit %s\n' "$status"
