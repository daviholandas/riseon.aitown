import { DurableObject } from "cloudflare:workers";
import { authenticate, enabled, maxSkew, profileOf } from "./protocol.js";
import { ingest, nextAlarm, retryDelay, silence, timeoutMs } from "./monitor.js";

export default {
  async fetch(request, env) {
    if (new URL(request.url).pathname !== "/v1/heartbeat") return new Response(null, { status: 404 });
    if (request.method !== "POST") return new Response(null, { status: 405 });
    const envelope = await authenticate(request, env, Date.now());
    if (envelope.status) return new Response(null, { status: envelope.status });
    return env.MONITORS.getByName(envelope.origin).fetch("https://monitor.invalid", {
      method: "POST",
      body: JSON.stringify(envelope),
    });
  },
};

export class Monitor extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.storage = ctx.storage;
    this.timeout = timeoutMs(env.HEARTBEAT_TIMEOUT_SECONDS);
    this.storage.sql.exec(`CREATE TABLE IF NOT EXISTS outbox (
      id INTEGER PRIMARY KEY, message TEXT NOT NULL, failures INTEGER NOT NULL DEFAULT 0,
      ready_at INTEGER NOT NULL
    )`);
  }

  firstMessage() {
    return this.storage.sql.exec("SELECT * FROM outbox ORDER BY id LIMIT 1").toArray()[0];
  }

  enqueue(now) {
    return (message) => this.storage.sql.exec("INSERT INTO outbox(message, ready_at) VALUES (?, ?)", message, now);
  }

  async schedule(state, now) {
    const message = this.firstMessage();
    const alarm = nextAlarm(state, this.timeout, message?.ready_at);
    if (Number.isFinite(alarm)) await this.storage.setAlarm(Math.max(now + 1000, alarm));
  }

  async fetch(request) {
    const envelope = await request.json();
    return this.ctx.blockConcurrencyWhile(async () => {
      const now = Date.now();
      if (Math.abs(envelope.stamp - now) > maxSkew) return new Response(null, { status: 401 });
      const state = this.storage.kv.get("state") ?? {};
      const status = this.storage.transactionSync(() => {
        const result = ingest(state, envelope, now, this.timeout, this.enqueue(now));
        if (result === 204) this.storage.kv.put("state", state);
        return result;
      });
      if (status === 204) await this.schedule(state, now);
      return new Response(null, { status });
    });
  }

  async alarm() {
    await this.ctx.blockConcurrencyWhile(async () => {
      const now = Date.now();
      const state = this.storage.kv.get("state");
      if (!state || !enabled(this.env, state.origin) || !profileOf(this.env, state.origin)) {
        await this.storage.deleteAll();
        return;
      }
      this.storage.transactionSync(() => {
        silence(state, now, this.timeout, this.enqueue(now));
        this.storage.kv.put("state", state);
      });
      const message = this.firstMessage();
      if (message && message.ready_at <= now) {
        // Leave a wakeup in storage even if execution ends during the HTTP call.
        await this.storage.setAlarm(now + 15_000);
        const { ok, retryAfter } = await sendTelegram(this.env, message.message);
        if (ok) {
          this.storage.sql.exec("DELETE FROM outbox WHERE id = ?", message.id);
        } else {
          const failures = message.failures + 1;
          const readyAt = Date.now() + retryDelay(failures, retryAfter);
          this.storage.sql.exec("UPDATE outbox SET failures = ?, ready_at = ? WHERE id = ?", failures, readyAt, message.id);
        }
      }
      await this.schedule(state, Date.now());
    });
  }
}

async function sendTelegram(env, text) {
  if (!env.TELEGRAM_ALERTS_TOKEN || !env.TELEGRAM_CHAT_ID) return { ok: false };
  try {
    const response = await fetch(`https://api.telegram.org/bot${env.TELEGRAM_ALERTS_TOKEN}/sendMessage`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ chat_id: env.TELEGRAM_CHAT_ID, text }),
      redirect: "manual",
      signal: AbortSignal.timeout(5000),
    });
    // Telegram sometimes uses an HTTP error with details in the JSON body.
    const body = await response.json().catch(() => ({}));
    if (response.ok && body.ok === true) return { ok: true };
    const retryAfter = Number(body.parameters?.retry_after) || Number(response.headers.get("retry-after")) || 0;
    return { ok: false, retryAfter };
  } catch {
    return { ok: false };
  }
}
