// How an alert looks. What it says is a small structure built by protocol.js and monitor.js:
//   { icon, title, fields: [[name, value]], action }
// Without an action the owner has nothing to do. A value is text, or { since: ms } for a moment that the phone shows
// as relative time.

const escapes = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };
const escape = (text) => String(text).replace(/[&<>"']/g, (c) => escapes[c]);

// The text inside is only for clients that do not know the tag.
function timeTag(ms, format) {
  const [, month, day, clock] = new Date(ms).toISOString().match(/-(\d\d)-(\d\d)T(\d\d:\d\d)/);
  return `<tg-time unix="${Math.floor(ms / 1000)}" format="${format}">${day}/${month} ${clock} UTC</tg-time>`;
}

const value = (v) => (typeof v === "object" ? timeTag(v.since, "r") : escape(v));
const quote = (action) => (action ? `<blockquote>${escape(action)}</blockquote>` : "");
const heading = ({ icon, title }) => escape(`${icon} ${title}`);

// Rich is the HTML of a Telegram rich message.
export function rich(alert, at) {
  const rows = alert.fields.map(([name, v]) => `<tr><td>${escape(name)}</td><td>${value(v)}</td></tr>`);
  return `<h3>${heading(alert)}</h3><table compact>${rows.join("")}</table>` +
    `${quote(alert.action)}<footer>${timeTag(at, "dt")}</footer>`;
}

// Plain is the HTML of sendMessage, for when Telegram does not take the rich form.
export function plain(alert, at) {
  return [
    `<b>${heading(alert)}</b>`,
    ...alert.fields.map(([name, v]) => `${escape(name)}: ${value(v)}`),
    quote(alert.action),
    `<i>${timeTag(at, "dt")}</i>`,
  ].filter(Boolean).join("\n");
}

// Both forms are kept in the outbox, so a retry sends the time of the alert and not of the delivery.
export const pack = (alert, at) => JSON.stringify({ rich: rich(alert, at), text: plain(alert, at) });

// Rows queued by an earlier version are bare text. None of them starts with "{": they start with an origin or "TESTE".
export function unpack(message) {
  if (message.startsWith("{")) {
    try {
      const stored = JSON.parse(message);
      if (typeof stored.rich === "string" && typeof stored.text === "string") return stored;
    } catch {
      // Not ours: send it as it is.
    }
  }
  return { text: message };
}
