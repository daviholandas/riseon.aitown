import { eventAlert } from "./protocol.js";

const minute = 60_000;
const reminders = [30 * minute, 120 * minute, 480 * minute, 1440 * minute];

export function timeoutMs(value) {
  const seconds = Number(value);
  return Number.isInteger(seconds) && seconds >= 60 && seconds <= 86400 ? seconds * 1000 : 10 * minute;
}

function duration(ms) {
  const minutes = Math.max(1, Math.floor(ms / minute));
  const days = Math.floor(minutes / 1440);
  const hours = Math.floor(minutes / 60) % 24;
  const rest = minutes % 60;
  return [days && `${days} d`, hours && `${hours} h`, rest && `${rest} min`].filter(Boolean).join(" ");
}

// What the monitor itself has to say; message.js decides how it looks.
function alert(icon, title, origin, action, ...fields) {
  return { icon, title, fields: [["Servidor", origin], ...fields], action };
}

function quiet(state, now, title, action) {
  return alert("⚫", title, state.origin, action,
    ["Sem resposta há", duration(now - state.lastSeen)], ["Desde", { since: state.lastSeen }]);
}

export function silence(state, now, timeout, enqueue, resuming = false) {
  if (!state.lastSeen || now < state.lastSeen + timeout) return;
  if (!state.down) {
    state.down = true;
    state.reminder = 0;
    state.remindAt = now + reminders[0];
    enqueue(quiet(state, now, `${state.origin} parou de responder`, "Confira se o servidor está ligado e conectado."));
  } else if (now >= state.remindAt && !resuming) {
    const title = `${state.origin} continua sem responder há ${duration(now - state.lastSeen)}`;
    enqueue(quiet(state, now, title, "Confira o servidor."));
    state.reminder = Math.min(state.reminder + 1, reminders.length - 1);
    state.remindAt = now + reminders[state.reminder];
  }
}

export function ingest(state, { origin, profile = "bright", stamp, packet }, now, timeout, enqueue) {
  if (stamp <= (state.stamp ?? 0)) return 409;
  if (packet.test && state.testAt && now - state.testAt < minute) return 429;
  if (!packet.test && packet.stream === state.stream && state.seq && packet.events[0]?.seq > state.seq + 1) return 409;
  state.origin = origin;
  state.stamp = stamp;
  if (packet.test) {
    state.testAt = now;
    enqueue(alert("🧪", `TESTE do vigia: aviso do ${origin} recebido`, origin, "Nenhuma ação necessária."));
    return 204;
  }

  silence(state, now, timeout, enqueue, true);
  if (state.down) {
    enqueue(alert("🟢", `${origin} voltou a responder`, origin, "Nenhuma ação necessária.",
      ["Durou", duration(now - state.lastSeen)]));
    state.down = false;
    state.remindAt = 0;
  }
  state.lastSeen = now;
  state.firstSeen ??= now;
  if (packet.stream && state.stream !== packet.stream) {
    state.stream = packet.stream;
    state.seq = 0;
    state.lastCheck = 0;
  }
  const checked = packet.checked * 1000;
  if (checked > (state.lastCheck ?? 0) && checked <= now + minute) state.lastCheck = checked;
  if (now - (state.lastCheck || state.firstSeen) >= 5 * minute) {
    if (!state.checkStale) {
      enqueue(alert("🔴", `${origin}: a verificação do servidor parou`, origin, "Confira o serviço do vigia.",
        ["Desde", { since: state.lastCheck || state.firstSeen }]));
    }
    state.checkStale = true;
  } else if (state.checkStale) {
    enqueue(alert("🟢", `${origin}: a verificação do servidor voltou`, origin, "Nenhuma ação necessária."));
    state.checkStale = false;
  }
  for (const event of packet.events) {
    if (event.seq <= (state.seq ?? 0)) continue;
    enqueue(eventAlert(origin, event, profile));
    state.seq = event.seq;
  }
  return 204;
}

export function nextAlarm(state, timeout, queuedAt) {
  const deadline = state.down ? state.remindAt : state.lastSeen && state.lastSeen + timeout;
  return Math.min(deadline || Infinity, queuedAt || Infinity);
}

export function retryDelay(failures, retryAfter = 0) {
  return Math.max(Math.min(3600, 15 * 2 ** Math.min(failures - 1, 8)), Math.min(86400, retryAfter)) * 1000;
}
