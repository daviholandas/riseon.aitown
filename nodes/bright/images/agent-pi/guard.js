// The factory's guard for pi, loaded with -e. pi never asks for permission, so this is the second layer behind
// --no-builtin-tools and --tools: any tool that is not one of the sandbox server is blocked. The status tells the
// connector that the guard is in place; it sends no prompt without it.
export default function (pi) {
  pi.on("session_start", (_event, ctx) => ctx.ui.setStatus("aitown-guard", "on"));
  pi.on("tool_call", (event) => {
    if (!event.toolName.startsWith("mcp__sandbox__")) {
      return { block: true, reason: "Refused by the factory: this is not a sandbox tool." };
    }
  });
}
