import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { ingest, nextAlarm, retryDelay, silence } from "../src/monitor.js";
import { key, runtime } from "./runtime.js";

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
