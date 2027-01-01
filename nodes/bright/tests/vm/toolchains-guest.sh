#!/usr/bin/env bash
# Runs inside the disposable guest of nodes/bright/tests/vm/toolchains-lab.sh.
#
#   toolchains-guest.sh sync                 provision /toolchains with the production list and lockfile
#   toolchains-guest.sh proof [stack ...]    one broker sandbox per stack: restore, build and test
#   toolchains-guest.sh report               print the measurements recorded so far
#
# Every sandbox is created by the real broker (gVisor, at most 1.5 vCPU), asking for 2048 MiB of the production limit's
# 8192 MiB, and reaches the package registries through the real egress proxy and its production allowlist. Each stage is a separate
# broker exec, so a stage can be repeated on its own; results live in /opt/aitown/toolchains-proof, never in /tmp.
set -euo pipefail

REPO=/opt/aitown/repo
OUT=/opt/aitown/toolchains-proof
PROJECT=aitown-bright
MEMORY_MB=2048
CPUS=1.5
STAGE_TIMEOUT=600

compose() {
  DOCKER_GID=$(getent group docker | cut -d: -f3) SANDBOX_BASE_IMAGE=aitown/sandbox-base:dev \
    docker compose -p "$PROJECT" --env-file "$REPO/nodes/bright/.env.example" \
    -f "$REPO/nodes/bright/compose.yaml" -f "$REPO/nodes/bright/compose.factory.yaml" \
    -f "$REPO/nodes/bright/compose.build.yaml" "$@"
}

sock() { echo "$(docker volume inspect -f '{{.Mountpoint}}' "${PROJECT}_broker-sock")/broker.sock"; }
broker() { curl -sS --max-time 120 --unix-socket "$(sock)" -H 'Content-Type: application/json' "$@"; }

sandbox_create() { # task
  broker -d "$(jq -cn --arg t "$1" --argjson m "$MEMORY_MB" --argjson c "$CPUS" \
    '{task_id: $t, memory_mb: $m, cpus: $c, ttl_seconds: 3600}')" http://broker/v1/sandboxes | jq -er .id
}

sandbox_delete() { broker -X DELETE "http://broker/v1/sandboxes/$1" >/dev/null 2>&1 || true; }

# A previous attempt may have left the task's sandbox behind: the broker allows one at a time.
sandbox_reset() { # task
  local id
  id=$(docker inspect -f '{{.Id}}' "aitown-sbx-$1" 2>/dev/null || true)
  [[ -n $id ]] || return 0
  sandbox_delete "$id"
  docker rm -f "$id" >/dev/null 2>&1 || true
}

CURRENT_ID=""
cleanup() {
  [[ -n $CURRENT_ID ]] || return 0
  sandbox_delete "$CURRENT_ID"
  docker rm -f "$CURRENT_ID" >/dev/null 2>&1 || true
  CURRENT_ID=""
}
trap cleanup EXIT

# The high-water mark of the sandbox container's cgroup: what the 2048 MiB limit is actually compared against.
memory_peak() { # sandbox id
  local cid path
  cid=$(docker inspect -f '{{.Id}}' "$1")
  for path in "/sys/fs/cgroup/system.slice/docker-$cid.scope/memory.peak" "/sys/fs/cgroup/docker/$cid/memory.peak"; do
    if [[ -r $path ]]; then cat "$path"; return; fi
  done
  echo 0
}

stage() { # sandbox id, workdir, stage name, command, expected exit code
  local id=$1 workdir=$2 name=$3 command=$4 want=${5:-0} payload start end response rc seconds
  payload=$(jq -cn --arg wd "$workdir" --arg cmd "$command" --argjson t "$STAGE_TIMEOUT" \
    '{command: ["bash", "-c", $cmd], workdir: $wd, timeout_seconds: $t}')
  start=$(date +%s.%N)
  response=$(curl -sS --max-time $((STAGE_TIMEOUT + 120)) --unix-socket "$(sock)" -H 'Content-Type: application/json' \
    -d "$payload" "http://broker/v1/sandboxes/$id/exec")
  end=$(date +%s.%N)
  rc=$(jq -r '.exit_code // -1' <<<"$response")
  seconds=$(awk -v s="$start" -v e="$end" 'BEGIN { printf "%.1f", e - s }')
  printf '%s\t%s\t%s\t%s\n' "$STACK" "$name" "$seconds" "$rc" >>"$OUT/results.tsv"
  jq -r '.stdout // ""' <<<"$response" >"$OUT/$STACK-$name.out"
  jq -r '.stderr // ""' <<<"$response" >"$OUT/$STACK-$name.err"
  if [[ $rc != "$want" ]]; then
    echo "FAIL: $STACK $name exited $rc, expected $want" >&2
    tail -n 20 "$OUT/$STACK-$name.err" >&2
    return 1
  fi
  printf '%s %s ok (exit %s, %s s)\n' "$STACK" "$name" "$rc" "$seconds"
}

# Records the version the toolchain really ran, so a proof cannot pass on the wrong one.
version_stage() { # sandbox id, workdir, command, expected substring
  local id=$1 workdir=$2 command=$3 expect=$4 payload response rc out
  payload=$(jq -cn --arg wd "$workdir" --arg cmd "$command" --argjson t 180 \
    '{command: ["bash", "-c", $cmd], workdir: $wd, timeout_seconds: $t}')
  response=$(curl -sS --max-time 300 --unix-socket "$(sock)" -H 'Content-Type: application/json' \
    -d "$payload" "http://broker/v1/sandboxes/$id/exec")
  rc=$(jq -r '.exit_code // -1' <<<"$response")
  out=$(jq -r '(.stdout // "") + (.stderr // "")' <<<"$response" | tr '\n' ' ' | sed 's/  */ /g' | cut -c1-160)
  printf '%s\tversion\t%s\t%s\n' "$STACK" "$out" "$rc" >>"$OUT/results.tsv"
  if [[ $rc != 0 || $out != *"$expect"* ]]; then
    echo "FAIL: $STACK version: esperava '$expect', veio '$out' (exit $rc)" >&2
    return 1
  fi
  printf '%s version ok (%s)\n' "$STACK" "$out"
}

# --- the minimal applications: an external dependency and a test each -------------------------------
files_dotnet() { # target framework, sdk version
  cat <<EOF
mkdir -p app tests
cat > global.json <<'JSON'
{"sdk": {"version": "$2"}}
JSON
cat > app/app.csproj <<'XML'
<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>$1</TargetFramework>
    <Nullable>enable</Nullable>
    <ImplicitUsings>enable</ImplicitUsings>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Newtonsoft.Json" Version="13.0.3" />
  </ItemGroup>
</Project>
XML
cat > app/Greeter.cs <<'CS'
using Newtonsoft.Json;

namespace App;

public static class Greeter
{
    public static string Greet(string name) => JsonConvert.SerializeObject(new { hello = name });
}
CS
cat > tests/tests.csproj <<'XML'
<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>$1</TargetFramework>
    <IsPackable>false</IsPackable>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Microsoft.NET.Test.Sdk" Version="17.11.1" />
    <PackageReference Include="xunit" Version="2.9.2" />
    <PackageReference Include="xunit.runner.visualstudio" Version="2.8.2" />
  </ItemGroup>
  <ItemGroup>
    <ProjectReference Include="../app/app.csproj" />
  </ItemGroup>
</Project>
XML
cat > tests/GreeterTests.cs <<'CS'
using App;
using Xunit;

public class GreeterTests
{
    [Fact]
    public void Greets() => Assert.Equal("{\"hello\":\"world\"}", Greeter.Greet("world"));
}
CS
EOF
}

files_node() {
  cat <<'EOF'
cat > package.json <<'JSON'
{
  "name": "tc-node",
  "version": "1.0.0",
  "private": true,
  "type": "module",
  "scripts": {
    "build": "esbuild index.js --bundle --format=esm --outfile=dist/index.js",
    "test": "node --test"
  },
  "dependencies": { "chalk": "5.3.0" },
  "devDependencies": { "esbuild": "0.24.0" }
}
JSON
cat > index.js <<'JS'
import chalk from 'chalk';

export const greet = (name) => chalk.green(`hello ${name}`);
JS
cat > index.test.js <<'JS'
import test from 'node:test';
import assert from 'node:assert/strict';
import { greet } from './index.js';

test('greets', () => assert.match(greet('world'), /hello world/));
JS
EOF
}

files_python() {
  cat <<'EOF'
cat > pyproject.toml <<'TOML'
[project]
name = "tc-python"
version = "0.1.0"
requires-python = ">=3.11"
dependencies = ["humanize==4.11.0"]

[dependency-groups]
dev = ["pytest==8.3.3"]
TOML
cat > app.py <<'PY'
import humanize


def describe(size: int) -> str:
    return humanize.naturalsize(size)
PY
cat > test_app.py <<'PY'
from app import describe


def test_describe():
    assert "kB" in describe(1024)
PY
EOF
}

files_go() {
  cat <<'EOF'
mkdir -p app
cat > go.mod <<'MOD'
module example.com/tc

go 1.24
MOD
cat > app/app.go <<'GO'
package app

import "github.com/google/uuid"

func New() string { return uuid.New().String() }
GO
cat > app/app_test.go <<'GO'
package app

import "testing"

func TestNew(t *testing.T) {
	if len(New()) != 36 {
		t.Fatal("expected a uuid")
	}
}
GO
EOF
}

files_rust() {
  cat <<'EOF'
cat > Cargo.toml <<'TOML'
[package]
name = "tc-rust"
version = "0.1.0"
edition = "2021"

[dependencies]
serde_json = "1.0.128"
TOML
mkdir -p src
cat > src/lib.rs <<'RS'
use serde_json::json;

pub fn greet(name: &str) -> String {
    json!({ "hello": name }).to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn greets() {
        assert_eq!(greet("world"), "{\"hello\":\"world\"}");
    }
}
RS
EOF
}

files_maven() {
  cat <<'EOF'
cat > pom.xml <<'XML'
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>example</groupId>
  <artifactId>tc-maven</artifactId>
  <version>1.0.0</version>
  <properties>
    <maven.compiler.release>21</maven.compiler.release>
    <project.build.sourceEncoding>UTF-8</project.build.sourceEncoding>
  </properties>
  <dependencies>
    <dependency>
      <groupId>org.junit.jupiter</groupId>
      <artifactId>junit-jupiter</artifactId>
      <version>5.11.3</version>
      <scope>test</scope>
    </dependency>
  </dependencies>
  <build>
    <plugins>
      <plugin>
        <groupId>org.apache.maven.plugins</groupId>
        <artifactId>maven-surefire-plugin</artifactId>
        <version>3.5.2</version>
      </plugin>
    </plugins>
  </build>
</project>
XML
mkdir -p src/main/java/example src/test/java/example
cat > src/main/java/example/Greeter.java <<'JAVA'
package example;

public final class Greeter {
  private Greeter() {}

  public static String greet(String name) {
    return "hello " + name;
  }
}
JAVA
cat > src/test/java/example/GreeterTest.java <<'JAVA'
package example;

import static org.junit.jupiter.api.Assertions.assertEquals;

import org.junit.jupiter.api.Test;

class GreeterTest {
  @Test
  void greets() {
    assertEquals("hello world", Greeter.greet("world"));
  }
}
JAVA
EOF
}

files_gradle() {
  cat <<'EOF'
cat > settings.gradle <<'GRADLE'
rootProject.name = 'tc-gradle'
GRADLE
cat > build.gradle <<'GRADLE'
plugins { id 'java' }
repositories { mavenCentral() }
dependencies {
  testImplementation 'org.junit.jupiter:junit-jupiter:5.11.3'
  testRuntimeOnly 'org.junit.platform:junit-platform-launcher'
}
test { useJUnitPlatform() }
GRADLE
mkdir -p src/main/java/example src/test/java/example
cat > src/main/java/example/Greeter.java <<'JAVA'
package example;

public final class Greeter {
  private Greeter() {}

  public static String greet(String name) {
    return "hello " + name;
  }
}
JAVA
cat > src/test/java/example/GreeterTest.java <<'JAVA'
package example;

import static org.junit.jupiter.api.Assertions.assertEquals;

import org.junit.jupiter.api.Test;

class GreeterTest {
  @Test
  void greets() {
    assertEquals("hello world", Greeter.greet("world"));
  }
}
JAVA
EOF
}

# stack name -> files generator and the three stages; WORKDIR is relative to the task workspace.
stack_stages() {
  case $1 in
    dotnet10) FILES=$(files_dotnet net10.0 10.0.405); WORKDIR=tests
      RESTORE='dotnet restore'; BUILD='dotnet build -c Release --no-restore'; TEST='dotnet test -c Release --no-build'
      VERSION='dotnet --version'; EXPECT='10.0.405' ;;
    dotnet11) FILES=$(files_dotnet net11.0 11.0.101); WORKDIR=tests
      RESTORE='dotnet restore'; BUILD='dotnet build -c Release --no-restore'; TEST='dotnet test -c Release --no-build'
      VERSION='dotnet --version'; EXPECT='11.0.101' ;;
    node-pnpm) FILES=$(files_node); WORKDIR=.
      # pnpm 12 refuses to run a dependency's build script until it is approved.
      RESTORE='pnpm install --allow-build esbuild'; BUILD='pnpm run build'; TEST='pnpm test'
      VERSION='node --version && pnpm --version'; EXPECT='v26.15.1' ;;
    node-npm) FILES=$(files_node); WORKDIR=.
      RESTORE='npm install'; BUILD='npm run build'; TEST='npm test'
      VERSION='node --version && npm --version'; EXPECT='v26.15.1' ;;
    python-uv) FILES=$(files_python); WORKDIR=.
      RESTORE='UV_PYTHON_DOWNLOADS=never uv sync'; BUILD='UV_PYTHON_DOWNLOADS=never uv run python -m compileall app.py'
      TEST='UV_PYTHON_DOWNLOADS=never uv run pytest -q'
      VERSION='UV_PYTHON_DOWNLOADS=never uv run python --version && uv --version'; EXPECT='3.14.11' ;;
    go) FILES=$(files_go); WORKDIR=.
      RESTORE='go mod tidy'; BUILD='go build ./...'; TEST='go test ./...'
      VERSION='go version'; EXPECT='go1.27.5' ;;
    rust) FILES=$(files_rust); WORKDIR=.
      RESTORE='cargo fetch'; BUILD='cargo build'; TEST='cargo test'
      VERSION='rustc --version'; EXPECT='1.101.0' ;;
    java-maven) FILES=$(files_maven); WORKDIR=.
      RESTORE='mvn -B -q -Dmaven.repo.local=/cache/m2 dependency:go-offline'
      BUILD='mvn -B -q -Dmaven.repo.local=/cache/m2 -DskipTests package'
      TEST='mvn -B -q -Dmaven.repo.local=/cache/m2 test'
      VERSION='mvn --version 2>/dev/null | head -1'; EXPECT='Apache Maven 3.10.3' ;;
    java-gradle) FILES=$(files_gradle); WORKDIR=.
      RESTORE='gradle --no-daemon -q dependencies'; BUILD='gradle --no-daemon -q classes'
      TEST='gradle --no-daemon -q test'
      VERSION='gradle --version 2>/dev/null | grep -i "^Gradle"'; EXPECT='Gradle 9.9.4' ;;
    # A version the inventory added: it must be installed and selectable by a project.
    node-inventory) FILES='printf "[tools]\nnode = \"24.5.0\"\n" > mise.toml'; WORKDIR=.
      RESTORE=''; BUILD=''; TEST='node --version'
      VERSION='node --version'; EXPECT='v24.5.0' ;;
    missing-version) FILES='printf "[tools]\ngo = \"1.26.0\"\n" > mise.toml'; WORKDIR=.
      RESTORE=''; BUILD=''; TEST='go version'; WANT=78 ;;
    *) echo "unknown stack: $1" >&2; return 2 ;;
  esac
}

proof() { # stack [stage]
  STACK=$1
  local only=${2:-}
  WANT=0
  VERSION=''
  EXPECT=''
  stack_stages "$STACK"
  local task="tc-${STACK//[^a-z0-9]/-}" id workdir peak ws
  # Cold: the workspace of an earlier attempt would leave its build outputs and caches behind.
  ws=$(docker volume inspect -f '{{.Mountpoint}}' "${PROJECT}_hermes-workspaces")
  rm -rf "${ws:?}/$task"
  sandbox_reset "$task"
  id=$(sandbox_create "$task")
  CURRENT_ID=$id
  workdir="/workspaces/$task/$WORKDIR"
  stage "$id" "/workspaces/$task" files "set -euo pipefail; $FILES"
  if [[ -n $RESTORE && ( -z $only || $only == restore ) ]]; then stage "$id" "$workdir" restore "$RESTORE"; fi
  if [[ -n $BUILD && ( -z $only || $only == build ) ]]; then stage "$id" "$workdir" build "$BUILD"; fi
  if [[ -n $TEST && ( -z $only || $only == test ) ]]; then stage "$id" "$workdir" test "$TEST" "$WANT"; fi
  if [[ -n ${VERSION:-} && -z $only ]]; then version_stage "$id" "$workdir" "$VERSION" "$EXPECT"; fi
  peak=$(memory_peak "$id")
  printf '%s\tpeak_mib\t%s\n' "$STACK" "$((peak / 1024 / 1024))" >>"$OUT/results.tsv"
  printf '%s peak %s MiB\n' "$STACK" "$((peak / 1024 / 1024))"
  cleanup
}

mkdir -p "$OUT"
touch "$OUT/results.tsv"

case ${1:-} in
  start) compose up -d --pull never sandbox-egress-proxy sandbox-broker ;;
  sync) shift; compose --profile init run --pull never --rm sandbox-toolchains-init "$@" ;;
  proof)
    shift
    status=0
    for stack in "$@"; do proof "$stack" || status=1; done
    exit "$status"
    ;;
  report) awk -F'\t' '{ printf "%-16s %-8s %8s %s\n", $1, $2, $3, $4 }' "$OUT/results.tsv" ;;
  *) echo "usage: $0 start | sync | proof <stack...> | report" >&2; exit 2 ;;
esac
