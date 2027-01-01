import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { ingest, nextAlarm, retryDelay, silence } from "../src/monitor.js";
import { eventText, profileOf, validPacket } from "../src/protocol.js";
import { handoverKey, key, runtime } from "./runtime.js";

const minute = 60_000;
const stream = "0123456789abcdef0123456789abcdef";
const valid = (stamp, events = []) => ({ stream, checked: Math.floor(stamp / 1000), paused: false, events });

function send(mf, stamp, packet, { secret = key, body = JSON.stringify(packet), origin = "bright", streamBody = false } = {}) {
  const signature = createHmac("sha256", secret).update(`v1\n${origin}\n${stamp}\n${body}`).digest("hex");
  return mf.dispatchFetch("https://watchdog.example.test/v1/heartbeat", {
    method: "POST",
    body: streamBody ? new ReadableStream({ start(controller) {
      for (let i = 0; i < body.length; i += 2048) controller.enqueue(new TextEncoder().encode(body.slice(i, i + 2048)));
      controller.close();
    } }) : body,
    duplex: "half",
    headers: { "x-watchdog-origin": origin, "x-watchdog-time": String(stamp), "x-watchdog-signature": signature },
  });
}

async function setup(t, sendMessage) {
  const mf = runtime(sendMessage);
  t.after(() => mf.dispose());
  const objects = await mf.getDurableObjectNamespace("MONITORS");
  return { mf, monitor: objects.getByName("bright") };
}

test("fake clock detects silence, increasing reminders and recovery", () => {
  const base = 1_800_000_000_000;
  const state = {};
  const texts = [];
  const enqueue = (text) => texts.push(text);
  const beat = (now) => ingest(state, { origin: "bright", stamp: now, packet: valid(now) }, now, 10 * minute, enqueue);
  assert.equal(beat(base), 204);
  assert.equal(nextAlarm(state, 10 * minute), base + 10 * minute);
  silence(state, base + 10 * minute - 1, 10 * minute, enqueue);
  assert.equal(texts.length, 0);
  silence(state, base + 10 * minute, 10 * minute, enqueue);
  silence(state, base + 11 * minute, 10 * minute, enqueue);
  assert.equal(texts.length, 1);
  assert.equal(nextAlarm(state, 10 * minute), base + 40 * minute);
  silence(state, base + 40 * minute, 10 * minute, enqueue);
  assert.equal(nextAlarm(state, 10 * minute), base + 160 * minute);
  assert.equal(beat(base + 50 * minute), 204);
  assert.match(texts[0], /bright parou de responder/);
  assert.match(texts[1], /continua sem responder há 40 min/);
  assert.match(texts[2], /voltou a responder após 50 min/);
});

test("local Worker refuses wrong HMAC, stale timestamp, replay, oversized body, and unlisted fields", async (t) => {
  const { mf } = await setup(t, () => Response.json({ ok: true }));
  const now = Date.now();
  const result = [
    (await send(mf, now, valid(now), { secret: "wrong" })).status,
    (await send(mf, now - 6 * minute, valid(now))).status,
    (await send(mf, now, valid(now))).status,
    (await send(mf, now, valid(now))).status,
    (await send(mf, now + 1, {}, { body: "x".repeat(8193) })).status,
    (await send(mf, now + 1, {}, { body: "x".repeat(8193), streamBody: true })).status,
    (await send(mf, now + 1, valid(now, [{ seq: 1, code: "disk", target: "<script>", kind: "owner", attempts: 0 }]))).status,
    (await send(mf, now, valid(now), { origin: "example-origin", secret: (194).toString(16).padStart(64, "0") })).status,
    (await send(mf, now, valid(now), { origin: "unknown" })).status,
  ];
  assert.deepEqual(result, [401, 401, 204, 409, 413, 413, 400, 204, 401]);
  t.diagnostic(`HTTP ${result.join(", ")} (wrong, old, valid, replay, large, chunked large, unknown target, second origin, unknown origin)`);
});

test("local Durable Object sends outage and recovery once", async (t) => {
  const texts = [];
  const { mf, monitor } = await setup(t, (text) => {
    texts.push(text);
    return Response.json({ ok: true });
  });
  const now = Date.now();
  assert.equal((await send(mf, now, valid(now))).status, 204);
  await monitor.silenceFor(11 * minute);
  await monitor.runAlarm();
  assert.equal((await send(mf, now + 1, valid(now + 1))).status, 204);
  await monitor.runAlarm();
  await monitor.runAlarm();
  assert.equal(texts.length, 2);
  assert.match(texts[0], /parou de responder/);
  assert.match(texts[1], /voltou a responder após 11 min/);
  t.diagnostic(texts.join(" / "));
});

test("local outbox survives restart and retries HTTP 429, 503, and timeout", async (t) => {
  const texts = [];
  let calls = 0;
  const persistence = await mkdtemp(join(tmpdir(), "watchdog-worker-"));
  const fakeTelegram = async (text) => {
    calls++;
    if (calls === 1) return Response.json({ ok: false, parameters: { retry_after: 20 } }, { status: 429 });
    if (calls === 2) return new Response(null, { status: 503 });
    if (calls === 3) {
      await delay(5500);
      return new Response(null, { status: 503 });
    }
    texts.push(text);
    return Response.json({ ok: true });
  };
  let mf = runtime(fakeTelegram, "./harness.js", persistence);
  t.after(async () => {
    await mf.dispose();
    await rm(persistence, { recursive: true, force: true });
  });
  const now = Date.now();
  const events = [{ seq: 1, code: "container-stopped", target: "caddy", kind: "resolved", attempts: 1 }];
  assert.equal(retryDelay(1, 20), 20_000);
  assert.equal((await send(mf, now, valid(now, events))).status, 204);
  await (await mf.getDurableObjectNamespace("MONITORS")).getByName("bright").runAlarm();
  await mf.dispose();
  mf = runtime(fakeTelegram, "./harness.js", persistence);
  const monitor = (await mf.getDurableObjectNamespace("MONITORS")).getByName("bright");
  assert.equal(await monitor.retryNow(), 1);
  assert.equal(await monitor.retryNow(), 2);
  assert.equal(await monitor.retryNow(), 3);
  assert.equal((await send(mf, now + 1, valid(now + 1, events))).status, 204);
  await monitor.runAlarm();
  assert.equal(calls, 4);
  assert.equal(texts.length, 1);
  t.diagnostic(`Telegram attempts: ${calls}, deliveries: ${texts.length}. ${texts[0]}`);
});

test("profiles refuse unconfigured origins and cross-profile reports", async (t) => {
  assert.equal(profileOf({ WATCHDOG_ORIGINS: "bright" }, "bright"), "bright");
  assert.equal(profileOf({ WATCHDOG_ORIGINS: "bright,handover" }, "handover"), null);
  assert.equal(profileOf({ WATCHDOG_ORIGINS: "bright,handover", WATCHDOG_PROFILES: "handover:admin" }, "handover"), null);
  assert.equal(profileOf({ WATCHDOG_ORIGINS: "bright,handover", WATCHDOG_PROFILES: "handover:handover" }, "handover"), "handover");

  const texts = [];
  const mf = runtime((text) => {
    texts.push(text);
    return Response.json({ ok: true });
  }, "./harness.js", undefined, {
    WATCHDOG_ORIGINS: "bright,handover,noprofile",
    WATCHDOG_PROFILES: "handover:handover",
    WATCHDOG_KEY_NOPROFILE: (196).toString(16).padStart(64, "0"),
  });
  t.after(() => mf.dispose());
  const now = Date.now();
  const cases = [
    // Origin without a profile is refused even with a valid key.
    ["noprofile without profile", now, valid(now), { origin: "noprofile", secret: (196).toString(16).padStart(64, "0") }, 401],
    // Handover key cannot sign a bright report, and vice versa.
    ["handover key on bright", now + 1, valid(now), { origin: "bright", secret: handoverKey }, 401],
    ["bright key on handover", now + 1, valid(now), { origin: "handover", secret: key }, 401],
    // Handover cannot report Bright-only targets/codes or non-zero repair attempts.
    ["handover reporting hermes", now + 2, valid(now, [{ seq: 1, code: "container-stopped", target: "hermes", kind: "owner", attempts: 0 }]), { origin: "handover", secret: handoverKey }, 400],
    ["handover reporting restore", now + 3, valid(now, [{ seq: 1, code: "restore", kind: "owner", attempts: 0 }]), { origin: "handover", secret: handoverKey }, 400],
    ["handover reporting headscale cert", now + 4, valid(now, [{ seq: 1, code: "certificate", target: "headscale", kind: "owner", attempts: 0 }]), { origin: "handover", secret: handoverKey }, 400],
    ["handover reporting attempts>0", now + 5, valid(now, [{ seq: 1, code: "disk", kind: "owner", attempts: 1 }]), { origin: "handover", secret: handoverKey }, 400],
    // Bright cannot report Handover-only codes.
    ["bright reporting app-stopped", now + 6, valid(now, [{ seq: 1, code: "app-stopped", target: "production/orders/db", kind: "owner", attempts: 0 }]), { origin: "bright", secret: key }, 400],
    ["bright reporting deployer-timer", now + 7, valid(now, [{ seq: 1, code: "deployer-timer", kind: "owner", attempts: 0 }]), { origin: "bright", secret: key }, 400],
    // Valid handover events succeed.
    ["handover app event", now + 8, valid(now, [
      { seq: 1, code: "app-unhealthy", target: "production/orders/web", kind: "owner", attempts: 0 },
      { seq: 2, code: "app-rolled-back", target: "staging/hello", kind: "owner", attempts: 0 },
      { seq: 3, code: "deployer-timer", kind: "owner", attempts: 0 },
      { seq: 4, code: "certificate", kind: "owner", attempts: 0 },
    ]), { origin: "handover", secret: handoverKey }, 204],
  ];
  for (const [label, stamp, packet, opts, want] of cases) {
    const res = await send(mf, stamp, packet, opts);
    assert.equal(res.status, want, `${label}: got ${res.status}, want ${want}`);
  }
  const monitor = (await mf.getDurableObjectNamespace("MONITORS")).getByName("handover");
  for (let i = 0; i < 4; i++) await monitor.runAlarm();
  assert.equal(texts.length, 4);
  assert.match(texts[0], /^handover: PRODUÇÃO · orders \(web\) falhou na verificação de saúde\. Confira a aplicação no handover\.$/);
  assert.match(texts[1], /^handover: staging · hello — a versão foi revertida \(versão anterior em execução\)\. Confira o deployer no handover\.$/);
  assert.match(texts[2], /^handover: O timer do deployer está parado\. Confira o aitown-deployer\.timer no handover\.$/);
  assert.match(texts[3], /^handover: Um certificado TLS precisa de atenção\. Confira os certificados do Caddy no handover\.$/);
});

test("handover rejects hostile app and service names", () => {
  const base = Date.now();
  const badTargets = [
    "dev/orders/web",
    "production/Orders/web",
    "production/../etc/passwd",
    "production/orders/<script>",
    "production/orders/web\nfake",
    "production/" + "a".repeat(42) + "/web",
    "production/orders/" + "b".repeat(42),
    "production/-bad/web",
    "production/orders",
    "production/orders/web/extra",
  ];
  for (const target of badTargets) {
    assert.equal(validPacket(valid(base, [{ seq: 1, code: "app-stopped", target, kind: "owner", attempts: 0 }]), "handover"), false, target);
  }
  assert.equal(validPacket(valid(base, [{ seq: 1, code: "app-failed", target: "production/orders/web", kind: "owner", attempts: 0 }]), "handover"), false);
  assert.equal(validPacket(valid(base, [{ seq: 1, code: "app-stopped", target: "production/" + "a".repeat(41) + "/" + "b".repeat(41), kind: "owner", attempts: 0 }]), "handover"), true);
});

test("many handover events stay ordered across multiple 32-event reports within 8 KiB", async (t) => {
  const texts = [];
  const mf = runtime((text) => {
    texts.push(text);
    return Response.json({ ok: true });
  });
  t.after(() => mf.dispose());
  const now = Date.now();
  const app = "a".repeat(41);
  const svc = "b".repeat(41);
  const makeBatch = (start, count) => Array.from({ length: count }, (_, i) => ({
    seq: start + i,
    code: i % 2 === 0 ? "app-stopped" : "app-unhealthy",
    target: `${i % 2 === 0 ? "production" : "staging"}/${app}/${svc}`,
    kind: "owner",
    attempts: 0,
  }));
  const batch1 = valid(now, makeBatch(1, 32));
  const batch2 = valid(now + 1000, makeBatch(33, 8));
  assert.ok(Buffer.byteLength(JSON.stringify(batch1)) <= 8192);
  assert.ok(Buffer.byteLength(JSON.stringify(batch2)) <= 8192);
  assert.equal((await send(mf, now, batch1, { origin: "handover", secret: handoverKey })).status, 204);
  assert.equal((await send(mf, now + 1000, batch2, { origin: "handover", secret: handoverKey })).status, 204);
  const monitor = (await mf.getDurableObjectNamespace("MONITORS")).getByName("handover");
  for (let i = 0; i < 40; i++) await monitor.runAlarm();
  assert.equal(texts.length, 40);
  assert.equal(texts[0], eventText("handover", batch1.events[0], "handover"));
  assert.equal(texts[39], eventText("handover", batch2.events[7], "handover"));
});

test("existing Bright Durable Object state continues working without migration", async () => {
  const base = 1_800_000_000_000;
  // Legacy state object created before WATCHDOG_PROFILES existed (no profile field).
  const legacyState = { origin: "bright", stamp: base, lastSeen: base, firstSeen: base, stream, seq: 1, lastCheck: base };
  const texts = [];
  const status = ingest(legacyState, { origin: "bright", stamp: base + 60_000, packet: valid(base + 60_000, [
    { seq: 2, code: "container-stopped", target: "hermes", kind: "owner", attempts: 2 },
  ]) }, base + 60_000, 10 * minute, (text) => texts.push(text));
  assert.equal(status, 204);
  assert.equal(texts.length, 1);
  assert.match(texts[0], /^bright: Hermes parou\. O vigia fez 2 tentativas de reinício\. Confira o serviço no bright\.$/);
});

test("bright accepts hermes-runner target while handover rejects it", () => {
  const base = Date.now();
  const event = { seq: 1, code: "container-stopped", target: "hermes-runner", kind: "owner", attempts: 1 };
  assert.equal(validPacket(valid(base, [event]), "bright"), true);
  assert.equal(validPacket(valid(base, [{ ...event, attempts: 0 }]), "handover"), false);
  assert.match(eventText("bright", event, "bright"), /^bright: executor do Hermes parou\. O vigia fez 1 tentativa de reinício\. Confira o serviço no bright\.$/);
});

test("bright accepts the agent targets while handover rejects them", () => {
  const base = Date.now();
  for (const target of ["agent-runtime", "agent-claude", "agent-claude-egress", "agent-codex", "agent-codex-egress",
    "agent-pi", "agent-pi-gateway", "agent-omp", "agent-omp-gateway", "agent-agy", "agent-agy-egress"]) {
    const event = { seq: 1, code: "container-stopped", target, kind: "owner", attempts: 0 };
    assert.equal(validPacket(valid(base, [event]), "bright"), true, target);
    assert.equal(validPacket(valid(base, [event]), "handover"), false, target);
  }
  const event = { seq: 1, code: "container-stopped", target: "agent-codex", kind: "owner", attempts: 2 };
  assert.match(eventText("bright", event, "bright"), /^bright: agente Codex parou\. O vigia fez 2 tentativas de reinício\. Confira o serviço no bright\.$/);
});
