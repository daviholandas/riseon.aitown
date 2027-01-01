import { Monitor as ProductionMonitor } from "../src/index.js";

export { default } from "../src/index.js";

// Test-only controls to move deadlines without waiting for minutes or exposing
// any control route in the deployed Worker.
export class Monitor extends ProductionMonitor {
  async silenceFor(ms) {
    const state = this.storage.kv.get("state");
    state.lastSeen = Date.now() - ms;
    this.storage.kv.put("state", state);
    await this.alarm();
  }

  async retryNow() {
    const message = this.firstMessage();
    if (!message?.failures) throw new Error("No failed delivery is queued");
    this.storage.sql.exec("UPDATE outbox SET ready_at = ? WHERE id = ?", Date.now(), message.id);
    await this.alarm();
    return message.failures;
  }

  // A row as an earlier version left it.
  async queueRaw(message) {
    this.storage.sql.exec("INSERT INTO outbox(message, ready_at) VALUES (?, ?)", message, Date.now());
  }

  async runAlarm() {
    await this.alarm();
  }
}
