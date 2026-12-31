import { convertV4MiniflareOptions, Miniflare, Response } from "miniflare";
import { fileURLToPath } from "node:url";

export const key = (193).toString(16).padStart(64, "0");
export const handoverKey = (195).toString(16).padStart(64, "0");

export function runtime(onTelegram, path = "./harness.js", resourcePersistencePath, extraBindings = {}) {
  const modules = [...new Set([path, "../src/index.js", "../src/protocol.js", "../src/monitor.js"])];
  return new Miniflare(convertV4MiniflareOptions({
    name: "watchdog-test",
    cf: false,
    compatibilityDate: "2026-02-24",
    resourcePersistencePath,
    modulesRoot: fileURLToPath(new URL("../", import.meta.url)),
    modules: modules.map((file) => ({ type: "ESModule", path: fileURLToPath(new URL(file, import.meta.url)) })),
    durableObjects: { MONITORS: { className: "Monitor", useSQLite: true } },
    bindings: {
      WATCHDOG_ORIGINS: "bright,example-origin,handover",
      WATCHDOG_PROFILES: "example-origin:bright,handover:handover",
      WATCHDOG_KEY_BRIGHT: key,
      WATCHDOG_KEY_EXAMPLE_ORIGIN: (194).toString(16).padStart(64, "0"),
      WATCHDOG_KEY_HANDOVER: handoverKey,
      HEARTBEAT_TIMEOUT_SECONDS: "600",
      TELEGRAM_ALERTS_TOKEN: "fixture-only",
      TELEGRAM_CHAT_ID: "fixture-chat",
      ...extraBindings,
    },
    outboundService: async (request) => {
      if (request.url !== "https://api.telegram.org/botfixture-only/sendMessage" || request.method !== "POST") {
        throw new Error("unexpected Worker outbound request");
      }
      const body = await request.json();
      if (body.chat_id !== "fixture-chat" || body.parse_mode !== undefined) throw new Error("unexpected Telegram format");
      const response = await onTelegram(body.text);
      return new Response(response.body, { status: response.status, headers: Object.fromEntries(response.headers) });
    },
  }));
}
