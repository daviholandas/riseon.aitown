export const maxBody = 8192;
export const maxSkew = 5 * 60_000;
const originPattern = /^[a-z][a-z0-9-]{0,23}$/;
const hex64 = /^[a-f0-9]{64}$/;

const services = new Map(Object.entries({
  headscale: "rede privada",
  caddy: "servidor web",
  "node-exporter": "coletor do servidor",
  vmagent: "envio de métricas",
  vmauth: "recebimento de métricas",
  victoriametrics: "armazenamento de métricas",
  dispatcher: "despachante",
  "dispatcher-egress-proxy": "saída do despachante",
  "notify-gateway": "notificações",
  "metrics-query": "consulta de métricas",
  "sandbox-egress-proxy": "saída do ambiente isolado",
  "sandbox-broker": "gerenciador de ambientes isolados",
  "credential-gateway": "serviço de credenciais",
  "hermes-egress-proxy": "saída do Hermes",
  hermes: "Hermes",
}));

const problems = new Map(Object.entries({
  "container-stopped": ["parou", "Confira o serviço no bright."],
  "container-missing": ["está ausente", "Confira a instalação no bright."],
  "container-unhealthy": ["falhou na verificação", "Confira o serviço no bright."],
  "container-loop": ["reinicia repetidamente", "Confira o serviço no bright."],
  "container-oom": ["parou por falta de memória", "Confira a memória e o serviço no bright."],
  "container-probe": ["não respondeu à verificação", "Confira o despachante e o servidor web."],
  docker: ["O Docker não respondeu", "Confira o Docker no bright."],
  disk: ["O disco está quase cheio", "Confira o espaço em disco no bright."],
  memory: ["Há pouca memória livre", "Confira o uso de memória no bright."],
  oom: ["O servidor encerrou um processo por falta de memória", "Confira o uso de memória no bright."],
  backup: ["O backup está atrasado", "Confira o último backup do bright."],
  restore: ["O teste de restauração está atrasado", "Confira o último teste de restauração."],
  units: ["Há serviços do sistema com falha", "Confira os serviços do bright."],
  certificate: ["O certificado precisa de atenção", "Confira a renovação do certificado."],
  tailscale: ["O Tailscale está desconectado", "Confira a rede privada do bright."],
  clock: ["O relógio está fora de sincronia", "Confira o serviço de horário do bright."],
  reboot: ["O servidor precisa reiniciar", "Agende um reinício do bright."],
}));

export function enabled(env, origin) {
  return originPattern.test(origin) && (env.WATCHDOG_ORIGINS ?? "").split(",").includes(origin);
}

export function validPacket(packet) {
  if (packet === null || typeof packet !== "object" ||
      typeof packet.stream !== "string" || !(/^([0-9a-f]{32})?$/.test(packet.stream)) ||
      !Number.isSafeInteger(packet.checked) || packet.checked < 0 || typeof packet.paused !== "boolean" ||
      !Array.isArray(packet.events) || packet.events.length > 32 ||
      (packet.test !== undefined && typeof packet.test !== "boolean")) return false;
  if ((!packet.stream || packet.test) && packet.events.length !== 0) return false;
  return packet.events.every((event, index) => event &&
    Number.isSafeInteger(event.seq) && event.seq > 0 &&
    (index === 0 || event.seq === packet.events[index - 1].seq + 1) &&
    problems.has(event.code) && ["owner", "resolved"].includes(event.kind) &&
    Number.isInteger(event.attempts) && event.attempts >= 0 && event.attempts <= 2 &&
    validTarget(event.code, event.target));
}

function validTarget(code, target) {
  if (code.startsWith("container-")) return services.has(target);
  if (code === "certificate") return target === "headscale" || target === "dashboard";
  return target === undefined;
}

export function eventText(origin, event) {
  const [problem, action] = problems.get(event.code);
  const description = event.code.startsWith("container-") ? `${services.get(event.target)} ${problem}` :
    event.code === "certificate" ? `${problem} (${event.target === "headscale" ? "rede privada" : "painel"})` : problem;
  const attempts = event.attempts === 1 ? "1 tentativa" : `${event.attempts} tentativas`;
  if (event.kind === "resolved") {
    const subject = event.code.startsWith("container-") ? services.get(event.target) : description;
    return `${origin}: ${subject} — situação normalizada${event.attempts ? ` após ${attempts}` : ""}.`;
  }
  const fix = event.code === "disk" ? "limpeza" : "reinício";
  return `${origin}: ${description}. ${event.attempts ? `O vigia fez ${attempts} de ${fix}. ` : ""}${action}`;
}

async function limitedBody(request) {
  if (Number(request.headers.get("content-length")) > maxBody) return null;
  const result = new Uint8Array(maxBody);
  let length = 0;
  const reader = request.body?.getReader();
  if (!reader) return result.subarray(0, 0);
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return result.subarray(0, length);
      if (length + value.byteLength > maxBody) {
        void reader.cancel().catch(() => {});
        return null;
      }
      result.set(value, length);
      length += value.byteLength;
    }
  } finally {
    reader.releaseLock();
  }
}

const encoder = new TextEncoder();

export async function authenticate(request, env, now) {
  const origin = request.headers.get("x-watchdog-origin") ?? "";
  const stamp = request.headers.get("x-watchdog-time") ?? "";
  const signature = request.headers.get("x-watchdog-signature") ?? "";
  if (!enabled(env, origin) || !/^\d{13}$/.test(stamp) || Math.abs(Number(stamp) - now) > maxSkew || !hex64.test(signature)) return { status: 401 };
  const key = env[`WATCHDOG_KEY_${origin.toUpperCase().replaceAll("-", "_")}`];
  if (typeof key !== "string" || !hex64.test(key)) return { status: 401 };
  const body = await limitedBody(request).catch(() => null);
  if (!body) return { status: 413 };
  const prefix = encoder.encode(`v1\n${origin}\n${stamp}\n`);
  const signed = new Uint8Array(prefix.length + body.length);
  signed.set(prefix);
  signed.set(body, prefix.length);
  const cryptoKey = await crypto.subtle.importKey("raw", encoder.encode(key), { name: "HMAC", hash: "SHA-256" }, false, ["verify"]);
  const mac = Uint8Array.from(signature.match(/../g), (byte) => Number.parseInt(byte, 16));
  if (!await crypto.subtle.verify("HMAC", cryptoKey, mac, signed)) return { status: 401 };
  let packet;
  try {
    packet = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(body));
  } catch {
    return { status: 400 };
  }
  if (!validPacket(packet)) return { status: 400 };
  return { origin, stamp: Number(stamp), packet };
}
