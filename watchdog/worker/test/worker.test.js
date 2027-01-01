import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { ingest, nextAlarm, retryDelay, silence } from "../src/monitor.js";
import { pack, plain, rich, unpack } from "../src/message.js";
import { eventAlert, problemCodes, profileOf, validPacket } from "../src/protocol.js";
import { handoverKey, key, runtime } from "./runtime.js";

const minute = 60_000;
const stream = "0123456789abcdef0123456789abcdef";
const valid = (stamp, events = []) => ({ stream, checked: Math.floor(stamp / 1000), paused: false, events });
const untimed = (html) => html.replace(/<footer>.*<\/footer>$/, "");
const title = (html) => html.match(/<h3>(.*?)<\/h3>/)[1];
const quote = (html) => html.match(/<blockquote>(.*?)<\/blockquote>/)[1];
const row = (name, v) => `<tr><td>${name}</td><td>${v}</td></tr>`;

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
  assert.equal(texts[0].title, "bright parou de responder");
  assert.equal(texts[1].title, "bright continua sem responder há 40 min");
  assert.deepEqual(texts[1].fields, [["Servidor", "bright"], ["Sem resposta há", "40 min"], ["Desde", { since: base }]]);
  assert.equal(texts[2].title, "bright voltou a responder");
  assert.deepEqual(texts[2].fields, [["Servidor", "bright"], ["Durou", "50 min"]]);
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
  assert.equal(title(texts[1]), "🟢 bright voltou a responder");
  assert.ok(texts[1].includes(row("Durou", "11 min")));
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
  assert.deepEqual(texts.map((text) => [title(text), quote(text)]), [
    ["🔴 PRODUÇÃO · orders (web) falhou na verificação de saúde", "Confira a aplicação no handover."],
    ["🔴 staging · hello — a versão foi revertida (versão anterior em execução)", "Confira o deployer no handover."],
    ["🔴 handover: o timer do deployer está parado", "Confira o aitown-deployer.timer no handover."],
    ["🟡 handover: um certificado TLS precisa de atenção", "Confira os certificados do Caddy no handover."],
  ]);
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
  assert.equal(untimed(texts[0]), untimed(rich(eventAlert("handover", batch1.events[0], "handover"), now)));
  assert.equal(untimed(texts[39]), untimed(rich(eventAlert("handover", batch2.events[7], "handover"), now)));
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
  assert.deepEqual(texts[0], {
    icon: "🔴", title: "bright: Hermes parou", action: "Confira o serviço no bright.",
    fields: [["Servidor", "bright"], ["Serviço", "Hermes"], ["Tentativas do vigia", "2 de reinício"]],
  });
});

test("bright accepts hermes-runner target while handover rejects it", () => {
  const base = Date.now();
  const event = { seq: 1, code: "container-stopped", target: "hermes-runner", kind: "owner", attempts: 1 };
  assert.equal(validPacket(valid(base, [event]), "bright"), true);
  assert.equal(validPacket(valid(base, [{ ...event, attempts: 0 }]), "handover"), false);
  assert.equal(eventAlert("bright", event, "bright").title, "bright: executor do Hermes parou");
  assert.deepEqual(eventAlert("bright", event, "bright").fields.at(-1), ["Tentativas do vigia", "1 de reinício"]);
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
  assert.equal(eventAlert("bright", event, "bright").title, "bright: agente Codex parou");
  assert.deepEqual(eventAlert("bright", event, "bright").fields.at(-1), ["Tentativas do vigia", "2 de reinício"]);
});

// Every tag closes in order, only the allowed ones appear and no bare "<" or "&" is left.
function wellFormed(html, allowed) {
  const open = [];
  const rest = html.replace(/<(\/?)([a-z0-9-]+)(?: [a-z]+(?:="[^"<>]*")?)*>/g, (_, closing, name) => {
    assert.ok(allowed.includes(name), `tag ${name} in ${html}`);
    if (closing) assert.equal(open.pop(), name, html);
    else open.push(name);
    return "";
  });
  assert.deepEqual(open, [], html);
  assert.doesNotMatch(rest, /[<>]|&(?!(amp|lt|gt|quot|#39);)/, html);
}
const richTags = ["h3", "table", "tr", "td", "blockquote", "footer", "tg-time"];
const plainTags = ["b", "i", "blockquote", "tg-time"];
const forms = (alert, at) => {
  wellFormed(rich(alert, at), richTags);
  wellFormed(plain(alert, at), plainTags);
};

test("every problem code of both profiles renders in both forms", () => {
  const targets = { bright: { "container-": "hermes", certificate: "dashboard" },
    handover: { "container-": "caddy", "app-failed": "production/orders", "app-rolled-back": "staging/hello", "app-": "production/orders/web" } };
  const yellow = ["disk", "memory", "certificate", "clock", "reboot", "backup", "restore"];
  for (const [profile, byCode] of Object.entries(targets)) {
    assert.ok(problemCodes(profile).length >= 17, profile);
    for (const code of problemCodes(profile)) {
      const target = Object.entries(byCode).find(([prefix]) => code.startsWith(prefix))?.[1];
      for (const kind of ["owner", "resolved"]) {
        const event = { seq: 1, code, target, kind, attempts: profile === "bright" ? 2 : 0 };
        assert.equal(validPacket(valid(Date.now(), [event]), profile), true, `${profile} ${code}`);
        const alert = eventAlert(profile, event, profile);
        assert.equal(alert.icon, kind === "resolved" ? "🟢" : yellow.includes(code) ? "🟡" : "🔴", code);
        // Only what is over asks for nothing.
        assert.equal(Boolean(alert.action), kind === "owner", code);
        assert.doesNotMatch(alert.title, /undefined/, code);
        forms(alert, Date.now());
        assert.doesNotMatch(plain(alert, Date.now()), /undefined|null|NaN/);
      }
    }
  }
});

test("the monitor's own alerts render in both forms, with the times it knows", () => {
  const base = Date.UTC(2027, 0, 2, 15, 4);
  const state = {};
  const alerts = [];
  const enqueue = (alert) => alerts.push(alert);
  const beat = (now, packet) => ingest(state, { origin: "bright", stamp: now, packet }, now, 10 * minute, enqueue);
  beat(base, valid(base));
  beat(base + 1, { ...valid(base), test: true });
  beat(base + 6 * minute, valid(base));
  beat(base + 7 * minute, valid(base + 7 * minute));
  silence(state, base + 17 * minute, 10 * minute, enqueue);
  silence(state, base + 47 * minute, 10 * minute, enqueue);
  beat(base + 48 * minute, valid(base + 48 * minute));
  assert.deepEqual(alerts.map((alert) => alert.icon), ["🧪", "🔴", "🟢", "⚫", "⚫", "🟢"]);
  for (const alert of alerts) forms(alert, base);
  assert.ok(plain(alerts[3], base + 17 * minute).includes(
    `Desde: <tg-time unix="${(base + 7 * minute) / 1000}" format="r">02/01 15:11 UTC</tg-time>`));
  assert.ok(rich(alerts[1], base).endsWith(
    `<footer><tg-time unix="${base / 1000}" format="dt">02/01 15:04 UTC</tg-time></footer>`));
});

test("every variable is escaped in both forms", () => {
  const hostile = `<a href="x">&'`;
  const alert = { icon: "🔴", title: hostile, fields: [[hostile, hostile]], action: hostile };
  forms(alert, Date.now());
  for (const html of [rich(alert, Date.now()), plain(alert, Date.now())]) {
    assert.equal(html.split("&lt;a href=&quot;x&quot;&gt;&amp;&#39;").length - 1, 4, html);
  }
  forms(eventAlert(hostile, { code: "disk", kind: "owner", attempts: 0 }), Date.now());
});

test("stored rows of an earlier version stay bare text", () => {
  for (const old of ["bright parou de responder.", "TESTE do vigia: aviso do bright recebido.", "{broken", "{\"text\":\"x\"}"]) {
    assert.deepEqual(unpack(old), { text: old });
  }
  const stored = unpack(pack(eventAlert("bright", { code: "disk", kind: "owner", attempts: 0 }), Date.now()));
  assert.equal(title(stored.rich), "🟡 bright: o disco está quase cheio");
  assert.ok(stored.text.startsWith("<b>🟡 bright: o disco está quase cheio</b>\n"));
});

const diskEvent = [{ seq: 1, code: "disk", kind: "owner", attempts: 0 }];

// Queues one alert and runs one delivery against a Telegram that answers each method as told.
async function deliver(t, answer) {
  const calls = [];
  const { mf, monitor } = await setup(t, (text, method, body) => {
    calls.push({ method, body });
    return answer(method);
  });
  const now = Date.now();
  assert.equal((await send(mf, now, valid(now, diskEvent))).status, 204);
  await monitor.runAlarm();
  return { calls, monitor };
}

test("Telegram receives the rich form and nothing else when it accepts it", async (t) => {
  const { calls, monitor } = await deliver(t, () => Response.json({ ok: true }));
  await monitor.runAlarm();
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "sendRichMessage");
  const { html, ...options } = calls[0].body.rich_message;
  assert.deepEqual(options, { skip_entity_detection: true });
  assert.deepEqual(Object.keys(calls[0].body).sort(), ["chat_id", "rich_message"]);
  assert.equal(title(html), "🟡 bright: o disco está quase cheio");
  wellFormed(html, richTags);
});

for (const status of [400, 404]) {
  test(`a ${status} on the rich form sends the plain one`, async (t) => {
    const { calls, monitor } = await deliver(t, (method) => method === "sendRichMessage" ?
      Response.json({ ok: false, error_code: status }, { status }) : Response.json({ ok: true }));
    await monitor.runAlarm();
    assert.deepEqual(calls.map((call) => call.method), ["sendRichMessage", "sendMessage"]);
    const { text, parse_mode: mode, link_preview_options: preview } = calls[1].body;
    assert.equal(mode, "HTML");
    assert.deepEqual(preview, { is_disabled: true });
    assert.ok(text.startsWith("<b>🟡 bright: o disco está quase cheio</b>\n"));
    wellFormed(text, plainTags);
    await assert.rejects(monitor.retryNow(), /No failed delivery/);
  });
}

for (const status of [429, 500, 503]) {
  test(`a ${status} on the rich form is retried without the plain one`, async (t) => {
    const { calls, monitor } = await deliver(t, () => Response.json({ ok: false, error_code: status }, { status }));
    assert.equal(await monitor.retryNow(), 1);
    assert.deepEqual(calls.map((call) => call.method), ["sendRichMessage", "sendRichMessage"]);
  });
}

test("a text row queued by the previous version is delivered as it was", async (t) => {
  const calls = [];
  const { mf, monitor } = await setup(t, (text, method, body) => {
    calls.push({ method, body });
    return Response.json({ ok: true });
  });
  const now = Date.now();
  assert.equal((await send(mf, now, valid(now))).status, 204);
  const old = "bright: Hermes parou. Confira o serviço no bright.";
  await monitor.queueRaw(old);
  await monitor.runAlarm();
  await monitor.runAlarm();
  assert.deepEqual(calls, [{ method: "sendMessage", body: { chat_id: "fixture-chat", text: old } }]);
});
