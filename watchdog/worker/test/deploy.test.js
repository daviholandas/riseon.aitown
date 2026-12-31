import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmod, copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const workerDir = join(dirname(fileURLToPath(import.meta.url)), "..");
const secrets = {
  TELEGRAM_ALERTS_TOKEN: "fixture-alerts-token",
  TELEGRAM_CHAT_ID: "fixture-chat",
  WATCHDOG_KEY_BRIGHT: "a".repeat(64),
  WATCHDOG_KEY_HANDOVER: "b".repeat(64),
};

async function fixture(t, secretValues = secrets) {
  const root = await mkdtemp(join(tmpdir(), "watchdog-deploy-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  const worker = join(root, "worker");
  const bin = join(root, "bin");
  await mkdir(join(worker, "node_modules", ".bin"), { recursive: true });
  await mkdir(bin, { recursive: true });
  await copyFile(join(workerDir, "deploy.sh"), join(worker, "deploy.sh"));
  await copyFile(join(workerDir, "wrangler.toml"), join(worker, "wrangler.toml"));
  await writeFile(join(worker, "node_modules", ".bin", "wrangler"), "#!/bin/sh\nexit 0\n");
  await chmod(join(worker, "deploy.sh"), 0o755);
  await chmod(join(worker, "node_modules", ".bin", "wrangler"), 0o755);
  const secretFile = join(root, "secrets.json");
  await writeFile(secretFile, JSON.stringify(secretValues));
  const log = join(root, "calls.log");
  const stdinLog = join(root, "stdin.json");
  await writeFile(join(bin, "sops"), '#!/usr/bin/env bash\nset -euo pipefail\ncat "${@: -1}"\n');
  await writeFile(
    join(bin, "npx"),
    `#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "$NPX_LOG"
if [[ " $* " == *" secret bulk "* ]]; then cat > "$NPX_STDIN_LOG"; fi
`,
  );
  await chmod(join(bin, "sops"), 0o755);
  await chmod(join(bin, "npx"), 0o755);
  const env = {
    ...process.env,
    PATH: `${bin}:${process.env.PATH}`,
    NPX_LOG: log,
    NPX_STDIN_LOG: stdinLog,
    WATCHDOG_WORKER_NAME: "private-watchdog-name",
    WATCHDOG_SECRETS_FILE: secretFile,
    CLOUDFLARE_ACCOUNT_ID: "fixture-account",
    CLOUDFLARE_API_TOKEN: "fixture-api-token",
  };
  return { worker, log, stdinLog, env };
}

function runDeploy(worker, env) {
  return spawnSync("bash", [join(worker, "deploy.sh")], { env, encoding: "utf8" });
}

test("deploy sends secrets on stdin and never in arguments", async (t) => {
  const f = await fixture(t);
  const result = runDeploy(f.worker, f.env);
  assert.equal(result.status, 0, result.stderr);
  const calls = (await readFile(f.log, "utf8")).trim().split("\n");
  assert.deepEqual(calls, [
    "--no-install wrangler secret bulk --name private-watchdog-name",
    "--no-install wrangler deploy --name private-watchdog-name",
  ]);
  for (const call of calls) {
    for (const value of Object.values(secrets)) assert.ok(!call.includes(value), "secret leaked into arguments");
  }
  assert.deepEqual(JSON.parse(await readFile(f.stdinLog, "utf8")), secrets);
});

test("deploy refuses the public default Worker name", async (t) => {
  const f = await fixture(t);
  const result = runDeploy(f.worker, { ...f.env, WATCHDOG_WORKER_NAME: "aitown-watchdog" });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /private name/);
});

test("deploy validates secrets before calling wrangler", async (t) => {
  const f = await fixture(t, { TELEGRAM_ALERTS_TOKEN: "only-token" });
  const result = runDeploy(f.worker, f.env);
  assert.notEqual(result.status, 0);
  assert.match(result.stderr + result.stdout, /invalid WATCHDOG secrets/);
  const calls = await readFile(f.log, "utf8").catch(() => "");
  assert.equal(calls, "");
});

test("deploy refuses an origin without a secret key", async (t) => {
  const f = await fixture(t, {
    TELEGRAM_ALERTS_TOKEN: secrets.TELEGRAM_ALERTS_TOKEN,
    TELEGRAM_CHAT_ID: secrets.TELEGRAM_CHAT_ID,
    WATCHDOG_KEY_BRIGHT: secrets.WATCHDOG_KEY_BRIGHT,
  });
  const result = runDeploy(f.worker, f.env);
  assert.notEqual(result.status, 0);
  assert.match(result.stderr + result.stdout, /missing secret for origin\(s\): handover/);
  const calls = await readFile(f.log, "utf8").catch(() => "");
  assert.equal(calls, "");
});

test("deploy refuses equal send keys for two origins", async (t) => {
  const f = await fixture(t, { ...secrets, WATCHDOG_KEY_HANDOVER: secrets.WATCHDOG_KEY_BRIGHT });
  const result = runDeploy(f.worker, f.env);
  assert.notEqual(result.status, 0);
  assert.match(result.stderr + result.stdout, /share the same send key/);
  const calls = await readFile(f.log, "utf8").catch(() => "");
  assert.equal(calls, "");
});
