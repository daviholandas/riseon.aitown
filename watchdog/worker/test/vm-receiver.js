import { readFileSync } from "node:fs";
import { createServer } from "node:https";
import { runtime } from "./runtime.js";

// This receiver is reached only through a disposable guest's SSH tunnel.
const extraBindings = {};
for (const name of ["WATCHDOG_ORIGINS", "WATCHDOG_PROFILES", "WATCHDOG_KEY_BRIGHT", "WATCHDOG_KEY_HANDOVER", "HEARTBEAT_TIMEOUT_SECONDS"]) {
  if (process.env[name]) extraBindings[name] = process.env[name];
}
const mf = runtime((text) => {
  process.stdout.write(`FAKE_TELEGRAM ${text}\n`);
  return Response.json({ ok: true });
}, "../src/index.js", undefined, extraBindings);
await mf.ready;
const server = createServer({ cert: readFileSync(process.argv[2]), key: readFileSync(process.argv[3]) }, async (req, res) => {
  try {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const response = await mf.dispatchFetch(`https://watchdog.example.test${req.url}`, {
      method: req.method,
      headers: req.headers,
      body: Buffer.concat(chunks),
    });
    res.writeHead(response.status).end();
  } catch {
    res.writeHead(500).end();
  }
});
server.listen(0, "127.0.0.1", () => process.stdout.write(`PORT ${server.address().port}\n`));
