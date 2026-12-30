#!/usr/bin/env bash
# The sync script against a fake mise and a temporary /toolchains: declared order, removal of what left the list,
# a failure that leaves the previous toolchains untouched, the stamp, the pinned artifacts and the wrappers.
# shellcheck source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
export AITOWN_TOOLCHAINS_LIST_HELPER=$HELPER
export AITOWN_TOOLCHAINS_FRONT_END=/usr/local/bin/aitown-mise
export AITOWN_MISE=$T/bin/mise
export AITOWN_TOOLCHAINS_ROOT=$T/toolchains
export AITOWN_TOOLCHAINS_LIST=$T/mise.toml
export AITOWN_TOOLCHAINS_LOCK=$T/mise.lock
export AITOWN_TOOLCHAINS_EXTRA=$T/extra.toml
export AITOWN_TOOLCHAINS_DOTNET_PINS=$T/dotnet-sdk.sha512
export AITOWN_TOOLCHAINS_RUST_PINS=$T/rust.sha256
export FAKE_MISE_INSTALLED=$T/installed.json
export FAKE_MISE_SHIMS=$T/shims.txt
export FAKE_ROOT=$T/toolchains
export AITOWN_TOOLCHAINS_FINGERPRINT=fingerprint-under-test

mkdir -p "$T/bin" "$T/artifacts/Sdk/11.0.101" "$T/artifacts/Sdk/10.0.405" \
  "$T/artifacts/dist" "$T/artifacts/rustup/archive/1.29.4/x86_64-unknown-linux-gnu"

cat >"$T/bin/mise" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case ${1:-} in
  install)
    if [[ -n ${FAKE_MISE_FAIL:-} ]]; then echo "mise: network is unreachable" >&2; exit 1; fi
    if [[ -n ${FAKE_RUSTUP_PINNED:-} && -n ${FAKE_ROOT:-} ]]; then
      mkdir -p "$FAKE_ROOT/cache/mise/rust"
      cp "$FAKE_RUSTUP_PINNED" "$FAKE_ROOT/cache/mise/rust/rustup-init"
    fi
    ;;
  ls) cat "$FAKE_MISE_INSTALLED" ;;
  which) exit 0 ;;
  reshim)
    # A shim exists for a binary whose installation is still on disk, like mise's.
    mkdir -p "$FAKE_ROOT/shims"
    while IFS=$'\t' read -r name path; do
      if [[ -n $name && -e $path ]]; then : >"$FAKE_ROOT/shims/$name"; fi
    done <"$FAKE_MISE_SHIMS"
    ;;
esac
SH
chmod +x "$T/bin/mise"

cat >"$T/mise.toml" <<'EOF'
[tools]
go = "1.27.5"
dotnet = ["11.0.101", "10.0.405"]
node = ["26.15.1", "22.24.0"]
rust = "1.101.0"
"aqua:jdx/mise" = "2026.12.19"
EOF
cat >"$T/extra.toml" <<'EOF'
[tools]
dotnet = "9.0.100"
node = "24.5.0"
"npm:pnpm" = "12.31.0"
EOF
cat >"$T/mise.lock" <<'EOF'
lockfile_version = 5

[[tools.dotnet]]
version = "11.0.101"

[[tools.dotnet]]
version = "10.0.405"

[[tools.rust]]
version = "1.101.0"

[[tools.go]]
version = "1.27.5"
EOF

# The artifacts the pins point at: a tarball per SDK, a manifest and an installer.
for version in 11.0.101 10.0.405; do
  mkdir -p "$T/build/$version/sdk/$version"
  : >"$T/build/$version/sdk/$version/dotnet"
  printf '%s\n' "$version" >"$T/build/$version/dotnet"
  tar -czf "$T/artifacts/Sdk/$version/dotnet-sdk-$version-linux-x64.tar.gz" -C "$T/build/$version" .
done
printf 'manifest\n' >"$T/artifacts/dist/channel-rust-1.101.0.toml"
cat >"$T/artifacts/rustup/archive/1.29.4/x86_64-unknown-linux-gnu/rustup-init" <<'SH'
#!/usr/bin/env bash
mkdir -p "$RUSTUP_HOME"
: >"$RUSTUP_HOME/bootstrapped"
SH
chmod +x "$T/artifacts/rustup/archive/1.29.4/x86_64-unknown-linux-gnu/rustup-init"
export FAKE_RUSTUP_PINNED=$T/artifacts/rustup/archive/1.29.4/x86_64-unknown-linux-gnu/rustup-init

{
  for version in 11.0.101 10.0.405; do
    printf '%s  file://%s/artifacts/Sdk/%s/dotnet-sdk-%s-linux-x64.tar.gz\n' \
      "$(sha512sum "$T/artifacts/Sdk/$version/dotnet-sdk-$version-linux-x64.tar.gz" | cut -d' ' -f1)" \
      "$T" "$version" "$version"
  done
} >"$T/dotnet-sdk.sha512"
{
  printf '%s  file://%s/artifacts/dist/channel-rust-1.101.0.toml\n' \
    "$(sha256sum "$T/artifacts/dist/channel-rust-1.101.0.toml" | cut -d' ' -f1)" "$T"
  printf '%s  file://%s/artifacts/rustup/archive/1.29.4/x86_64-unknown-linux-gnu/rustup-init\n' \
    "$(sha256sum "$T/artifacts/rustup/archive/1.29.4/x86_64-unknown-linux-gnu/rustup-init" | cut -d' ' -f1)" "$T"
} >"$T/rust.sha256"

cat >"$T/installed.json" <<EOF
{
  "go": [{"version": "1.27.5", "installed": true, "install_path": "$T/toolchains/installs/go/1.27.5"}],
  "dotnet": [
    {"version": "11.0.101", "installed": true, "install_path": "$T/toolchains/dotnet-root"},
    {"version": "10.0.405", "installed": true, "install_path": "$T/toolchains/dotnet-root"},
    {"version": "9.0.100", "installed": true, "install_path": "$T/toolchains/dotnet-root"},
    {"version": "9.9.9", "installed": true, "install_path": "$T/toolchains/dotnet-root"}
  ],
  "node": [
    {"version": "26.15.1", "installed": true, "install_path": "$T/toolchains/installs/node/26.15.1"},
    {"version": "22.24.0", "installed": true, "install_path": "$T/toolchains/installs/node/22.24.0"},
    {"version": "24.5.0", "installed": true, "install_path": "$T/toolchains/installs/node/24.5.0"},
    {"version": "20.0.0", "installed": true, "install_path": "$T/toolchains/installs/node/20.0.0"}
  ],
  "rust": [{"version": "1.101.0", "installed": true, "install_path": "$T/toolchains/installs/rust/1.101.0"}],
  "aqua:jdx/mise": [{"version": "2026.12.19", "installed": true, "install_path": "$T/toolchains/installs/aqua-jdx-mise/2026.12.19"}],
  "npm:pnpm": [{"version": "12.31.0", "installed": true, "install_path": "$T/toolchains/installs/npm-pnpm/12.31.0"}],
  "bun": [{"version": "1.5.0", "installed": true, "install_path": "$T/toolchains/installs/bun/1.5.0"}]
}
EOF
mkdir -p "$T/toolchains/installs/go/1.27.5" "$T/toolchains/installs/node/26.15.1" \
  "$T/toolchains/installs/maven/3.10.3" "$T/toolchains/dotnet-root"
printf 'go\t%s/toolchains/installs/go/1.27.5\n' "$T" >"$T/shims.txt"
printf 'node\t%s/toolchains/installs/node/26.15.1\n' "$T" >>"$T/shims.txt"
printf 'dotnet\t%s/toolchains/dotnet-root\n' "$T" >>"$T/shims.txt"
printf 'mvn\t%s/toolchains/installs/maven/3.10.3\n' "$T" >>"$T/shims.txt"
printf 'bun\t%s/toolchains/installs/bun/1.5.0\n' "$T" >>"$T/shims.txt"

mkdir -p "$T/toolchains/installs/node/20.0.0" "$T/toolchains/installs/bun/1.5.0" \
  "$T/toolchains/dotnet-root/sdk/9.9.9/keep" "$T/toolchains/dotnet-root/sdk/9.0.100" \
  "$T/toolchains/dotnet-root/shared/Microsoft.NETCore.App/9.0.1" \
  "$T/toolchains/dotnet-root/shared/Microsoft.NETCore.App/9.0.9"
printf '{"runtimeOptions":{"framework":{"version":"9.0.9"}}}' \
  >"$T/toolchains/dotnet-root/sdk/9.9.9/dotnet.runtimeconfig.json"
printf '{"runtimeOptions":{"framework":{"version":"9.0.1"}}}' \
  >"$T/toolchains/dotnet-root/sdk/9.0.100/dotnet.runtimeconfig.json"
# What an interrupted sync leaves behind: a staged SDK that never reached the shared root.
mkdir -p "$T/toolchains/.aitown-sync/dotnet-11.0.101/sdk/11.0.101"

run_sync() {
  set +e
  SYNC_OUT=$("$SYNC" 2>&1)
  SYNC_RC=$?
  set -e
  if [[ $SYNC_RC -ne 0 && -n ${TOOLCHAINS_TEST_DEBUG:-} ]]; then printf '%s\n' "$SYNC_OUT" >&2; fi
}

# --- 1. declared order, additions appended, backend names kept ---------------------------------------
run_sync
equals "sync termina bem" 0 "$SYNC_RC"
effective=$(cat "$T/toolchains/mise.toml" 2>/dev/null || true)
contains "a lista efetiva mantém a ordem declarada do .NET" 'dotnet = ["11.0.101", "10.0.405", "9.0.100"]' "$effective"
contains "a lista efetiva mantém a ordem declarada do Node" 'node = ["26.15.1", "22.24.0", "24.5.0"]' "$effective"
contains "o backend aqua fica entre aspas" '"aqua:jdx/mise" = "2026.12.19"' "$effective"
contains "o backend npm fica entre aspas" '"npm:pnpm" = "12.31.0"' "$effective"

# --- 2. o que saiu da lista sai do volume, dos shims e dos wrappers ---------------------------------
not_contains "a versão removida sai da lista efetiva" "20.0.0" "$effective"
not_contains "a ferramenta removida sai da lista efetiva" "bun" "$effective"
check "a versão removida sai do volume" test ! -e "$T/toolchains/installs/node/20.0.0"
check "a ferramenta removida sai do volume" test ! -e "$T/toolchains/installs/bun/1.5.0"
check "o SDK removido sai da raiz compartilhada do .NET" test ! -e "$T/toolchains/dotnet-root/sdk/9.9.9"
check "o runtime do SDK removido sai junto" test ! -e "$T/toolchains/dotnet-root/shared/Microsoft.NETCore.App/9.0.9"
check "o runtime de um SDK que fica continua" test -d "$T/toolchains/dotnet-root/shared/Microsoft.NETCore.App/9.0.1"
equals "o executável dotnet é o do SDK mais novo" "11.0.101" "$(cat "$T/toolchains/dotnet-root/dotnet")"
check "o SDK que continua na lista fica" test -d "$T/toolchains/dotnet-root/sdk/11.0.101"
check "o shim da ferramenta removida sai" test ! -e "$T/toolchains/shims/bun"
check "o wrapper da ferramenta removida sai" test ! -e "$T/toolchains/wrappers/bun"
check "o wrapper de uma ferramenta que fica existe" test -e "$T/toolchains/wrappers/go"

# --- 3. carimbo no volume ----------------------------------------------------------------------------
equals "o carimbo vai para o volume" "fingerprint-under-test" "$(cat "$T/toolchains/.aitown-stamp" 2>/dev/null || true)"

# --- 4. os artefatos fixados são conferidos antes de extrair ou executar -----------------------------
check "o SDK fixado foi extraído" test -e "$T/toolchains/dotnet-root/sdk/11.0.101/dotnet"
check "o rustup fixado foi executado" test -e "$T/toolchains/rustup/bootstrapped"

# --- 5. o wrapper do Maven usa o cache em disco e não inventa opções da JVM --------------------------
mvn_wrapper=$(cat "$T/toolchains/wrappers/mvn" 2>/dev/null || true)
contains "o Maven usa o repositório local no cache em disco" "<localRepository>/cache/m2</localRepository>" "$mvn_wrapper"
not_contains "o wrapper do Maven não mexe em JAVA_TOOL_OPTIONS" "JAVA_TOOL_OPTIONS" "$mvn_wrapper"
not_contains "o wrapper do gradle não existe mais" "gradle" "$(ls "$T/toolchains/wrappers")"

# --- 6. artefato adulterado: recusado antes de extrair ou executar ------------------------------------
rm -rf "$T/toolchains/dotnet-root" "$T/toolchains/rustup"
printf '%s  file://%s/artifacts/Sdk/11.0.101/dotnet-sdk-11.0.101-linux-x64.tar.gz\n' \
  "$(printf '0%.0s' {1..128})" "$T" >"$T/dotnet-sdk.sha512"
run_sync
[[ $SYNC_RC -ne 0 ]] && ok "artefato adulterado falha o sync" || no "artefato adulterado falha o sync"
contains "a recusa diz que o digest não confere" "does not match the pinned" "$SYNC_OUT"
check "nada foi extraído do artefato adulterado" test ! -e "$T/toolchains/dotnet-root/sdk/11.0.101"
check "nada foi executado do artefato adulterado" test ! -e "$T/toolchains/rustup/bootstrapped"

# --- 7. falha no sync: as ferramentas anteriores ficam intactas ---------------------------------------
{
  for version in 11.0.101 10.0.405; do
    printf '%s  file://%s/artifacts/Sdk/%s/dotnet-sdk-%s-linux-x64.tar.gz\n' \
      "$(sha512sum "$T/artifacts/Sdk/$version/dotnet-sdk-$version-linux-x64.tar.gz" | cut -d' ' -f1)" \
      "$T" "$version" "$version"
  done
} >"$T/dotnet-sdk.sha512"
run_sync
equals "sync de novo termina bem" 0 "$SYNC_RC"
before_list=$(cat "$T/toolchains/mise.toml" 2>/dev/null || true)
before_wrappers=$(ls "$T/toolchains/wrappers" | sort | tr '\n' ' ')
rm -f "$T/toolchains/.aitown-stamp"
export FAKE_MISE_FAIL=1
run_sync
[[ $SYNC_RC -ne 0 ]] && ok "sync com rede indisponível falha" || no "sync com rede indisponível falha"
equals "a lista anterior fica intacta" "$before_list" "$(cat "$T/toolchains/mise.toml" 2>/dev/null || true)"
equals "os wrappers anteriores ficam intactos" "$before_wrappers" "$(ls "$T/toolchains/wrappers" | sort | tr '\n' ' ')"
check "nenhum carimbo é gravado numa falha" test ! -e "$T/toolchains/.aitown-stamp"
unset FAKE_MISE_FAIL

finish
