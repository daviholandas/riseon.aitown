export const maxBody = 8192;
export const maxSkew = 5 * 60_000;
const originPattern = /^[a-z][a-z0-9-]{0,23}$/;
const hex64 = /^[a-f0-9]{64}$/;
const namePart = "[a-z0-9][a-z0-9-]{0,40}";
const appTarget = new RegExp(`^(production|staging)/(${namePart})$`);
const appServiceTarget = new RegExp(`^(production|staging)/(${namePart})/(${namePart})$`);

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
  "hermes-runner": "executor do Hermes",
  "agent-runtime": "executor dos agentes",
  "agent-claude": "agente Claude Code",
  "agent-claude-egress": "saída do agente Claude Code",
  "agent-codex": "agente Codex",
  "agent-codex-egress": "saída do agente Codex",
  "agent-pi": "agente pi",
  "agent-pi-gateway": "credenciais do agente pi",
  // pi replaced omp. A server not yet updated still reports these; remove them once every server is updated.
  "agent-omp": "agente omp",
  "agent-omp-gateway": "credenciais do agente omp",
  "agent-agy": "agente agy",
  "agent-agy-egress": "saída do agente agy",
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

const handoverServices = new Map(Object.entries({
  caddy: "servidor web",
  "node-exporter": "coletor do servidor",
  vmagent: "envio de métricas",
}));

const handoverProblems = new Map(Object.entries({
  "container-stopped": ["parou", (origin) => `Confira o serviço no ${origin}.`],
  "container-missing": ["está ausente", (origin) => `Confira a instalação no ${origin}.`],
  "container-unhealthy": ["falhou na verificação", (origin) => `Confira o serviço no ${origin}.`],
  "container-loop": ["reinicia repetidamente", (origin) => `Confira o serviço no ${origin}.`],
  "container-oom": ["parou por falta de memória", (origin) => `Confira a memória e o serviço no ${origin}.`],
  "app-stopped": ["parou", (origin) => `Confira a aplicação no ${origin}.`],
  "app-loop": ["reinicia repetidamente", (origin) => `Confira a aplicação no ${origin}.`],
  "app-unhealthy": ["falhou na verificação de saúde", (origin) => `Confira a aplicação no ${origin}.`],
  "app-failed": ["a versão falhou e não foi recuperada", (origin) => `Confira o deployer no ${origin}.`],
  "app-rolled-back": ["a versão foi revertida (versão anterior em execução)", (origin) => `Confira o deployer no ${origin}.`],
  "deployer-timer": ["O timer do deployer está parado", (origin) => `Confira o aitown-deployer.timer no ${origin}.`],
  "deployer-stale": ["O deployer está sem uma execução bem-sucedida recente", (origin) => `Confira o aitown-deployer no ${origin}.`],
  docker: ["O Docker não respondeu", (origin) => `Confira o Docker no ${origin}.`],
  disk: ["O disco está quase cheio", (origin) => `Confira o espaço em disco no ${origin}.`],
  memory: ["Há pouca memória livre", (origin) => `Confira o uso de memória no ${origin}.`],
  oom: ["O servidor encerrou um processo por falta de memória", (origin) => `Confira o uso de memória no ${origin}.`],
  backup: ["O backup está atrasado ou falhou", (origin) => `Confira o último backup no ${origin}.`],
  units: ["Há serviços do sistema com falha", (origin) => `Confira os serviços no ${origin}.`],
  certificate: ["Um certificado TLS precisa de atenção", (origin) => `Confira os certificados do Caddy no ${origin}.`],
  tailscale: ["O Tailscale está desconectado", (origin) => `Confira a rede privada no ${origin}.`],
  clock: ["O relógio está fora de sincronia", (origin) => `Confira o serviço de horário no ${origin}.`],
  reboot: ["O servidor precisa reiniciar", (origin) => `Agende um reinício no ${origin}.`],
}));

const validProfiles = new Set(["bright", "handover"]);

export function profileOf(env, origin) {
  if (!originPattern.test(origin)) return null;
  const raw = env.WATCHDOG_PROFILES;
  if (typeof raw === "string" && raw.trim() !== "") {
    for (const entry of raw.split(",")) {
      const idx = entry.indexOf(":");
      if (idx <= 0) continue;
      const name = entry.slice(0, idx).trim();
      const profile = entry.slice(idx + 1).trim();
      if (name === origin) return validProfiles.has(profile) ? profile : null;
    }
  }
  return origin === "bright" ? "bright" : null;
}

export function enabled(env, origin) {
  return originPattern.test(origin) && (env.WATCHDOG_ORIGINS ?? "").split(",").includes(origin);
}

export function validPacket(packet, profile = "bright") {
  if (!validProfiles.has(profile)) return false;
  if (packet === null || typeof packet !== "object" ||
      typeof packet.stream !== "string" || !(/^([0-9a-f]{32})?$/.test(packet.stream)) ||
      !Number.isSafeInteger(packet.checked) || packet.checked < 0 || typeof packet.paused !== "boolean" ||
      !Array.isArray(packet.events) || packet.events.length > 32 ||
      (packet.test !== undefined && typeof packet.test !== "boolean")) return false;
  if ((!packet.stream || packet.test) && packet.events.length !== 0) return false;
  const allowedProblems = profile === "handover" ? handoverProblems : problems;
  const maxAttempts = profile === "handover" ? 0 : 2;
  return packet.events.every((event, index) => event &&
    Number.isSafeInteger(event.seq) && event.seq > 0 &&
    (index === 0 || event.seq === packet.events[index - 1].seq + 1) &&
    allowedProblems.has(event.code) && ["owner", "resolved"].includes(event.kind) &&
    Number.isInteger(event.attempts) && event.attempts >= 0 && event.attempts <= maxAttempts &&
    validTarget(event.code, event.target, profile));
}

function validTarget(code, target, profile = "bright") {
  if (profile === "handover") {
    if (code.startsWith("container-")) return typeof target === "string" && handoverServices.has(target);
    if (code === "app-stopped" || code === "app-loop" || code === "app-unhealthy") {
      return typeof target === "string" && appServiceTarget.test(target);
    }
    if (code === "app-failed" || code === "app-rolled-back") {
      return typeof target === "string" && appTarget.test(target);
    }
    return target === undefined;
  }
  if (code.startsWith("container-")) return services.has(target);
  if (code === "certificate") return target === "headscale" || target === "dashboard";
  return target === undefined;
}

// Problems that give the owner time to act. The others stop something now.
const warnings = new Set(["disk", "memory", "certificate", "clock", "reboot", "backup", "restore"]);
// What a problem without a service is about, for the message that says it is over.
const subjects = new Map(Object.entries({
  docker: "Docker",
  disk: "espaço em disco",
  memory: "memória",
  oom: "memória",
  backup: "backup",
  restore: "teste de restauração",
  units: "serviços do sistema",
  certificate: "certificado",
  tailscale: "Tailscale",
  clock: "relógio",
  reboot: "reinício pendente",
  "deployer-timer": "timer do deployer",
  "deployer-stale": "deployer",
}));
const environments = { production: "PRODUÇÃO", staging: "staging" };

const lower = (text) => text[0].toLowerCase() + text.slice(1);

export const problemCodes = (profile) => [...(profile === "handover" ? handoverProblems : problems).keys()];

// eventAlert says what one event means. message.js decides how it looks.
export function eventAlert(origin, event, profile = "bright") {
  const resolved = event.kind === "resolved";
  const icon = resolved ? "🟢" : warnings.has(event.code) ? "🟡" : "🔴";
  const container = event.code.startsWith("container-");
  const fields = [["Servidor", origin]];
  let subject, sentence, action;
  if (profile === "handover") {
    const [problem, actionFn] = handoverProblems.get(event.code);
    action = actionFn(origin);
    if (event.code.startsWith("app-")) {
      // The app leads the title, so a production problem shows first in the notification.
      const [env, app, svc] = event.target.split("/");
      fields.push(["Ambiente", environments[env]], ["Aplicação", app]);
      if (svc) fields.push(["Serviço", svc]);
      subject = `${environments[env]} · ${app}${svc ? ` (${svc})` : ""}`;
      const sep = event.code === "app-failed" || event.code === "app-rolled-back" ? " — " : " ";
      sentence = `${subject}${sep}${problem}`;
    } else {
      const name = container ? handoverServices.get(event.target) : undefined;
      if (name) fields.push(["Serviço", name]);
      subject = `${origin}: ${name ?? subjects.get(event.code)}`;
      sentence = `${origin}: ${name ? `${name} ${problem}` : lower(problem)}`;
    }
  } else {
    const [problem, fix] = problems.get(event.code);
    action = fix;
    const name = container ? services.get(event.target) : undefined;
    if (name) fields.push(["Serviço", name]);
    const where = event.code === "certificate" ? ` (${event.target === "headscale" ? "rede privada" : "painel"})` : "";
    subject = `${origin}: ${name ?? subjects.get(event.code)}${where}`;
    sentence = `${origin}: ${name ? `${name} ${problem}` : lower(problem)}${where}`;
    if (event.attempts) {
      fields.push(["Tentativas do vigia", `${event.attempts} de ${event.code === "disk" ? "limpeza" : "reinício"}`]);
    }
  }
  if (resolved) return { icon, title: `${subject} de volta ao normal`, fields };
  return { icon, title: sentence, fields, action };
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
  const profile = profileOf(env, origin);
  if (!enabled(env, origin) || !profile || !/^\d{13}$/.test(stamp) || Math.abs(Number(stamp) - now) > maxSkew || !hex64.test(signature)) return { status: 401 };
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
  if (!validPacket(packet, profile)) return { status: 400 };
  return { origin, profile, stamp: Number(stamp), packet };
}
