// Axon DeepSeek Harness read-only subagent observability bridge plugin.
// Embedded into axond and loaded via `dsh --profile headless --patch <patch.yml>`.
// Strictly forwards ONLY subagent events (`origin === "subagent" || parentSession`)
// as compact NDJSON lines over the inherited ExtraFD pipe (AXON_DSH_BRIDGE_FD).
// Fail-open: all errors are swallowed so this plugin can never crash or block dsh.
import net from "node:net";

export const name = "axon-subagent-bridge";

const bridgeFd = Number(process.env.AXON_DSH_BRIDGE_FD || "0");
let disabled = !Number.isInteger(bridgeFd) || bridgeFd < 3;
let bridgeStream = null;
let stallTimer = null;

function clearStallTimer() {
  if (stallTimer) {
    clearTimeout(stallTimer);
    stallTimer = null;
  }
}

if (!disabled) {
  try {
    bridgeStream = new net.Socket({
      fd: bridgeFd,
      readable: false,
      writable: true,
      highWaterMark: 16 * 1024,
    });
    if (bridgeStream._handle && typeof bridgeStream._handle.setBlocking === "function") {
      bridgeStream._handle.setBlocking(false);
    }
    bridgeStream.on("error", () => {
      disabled = true;
      clearStallTimer();
    });
    bridgeStream.on("drain", clearStallTimer);
    if (typeof bridgeStream.unref === "function") {
      bridgeStream.unref();
    }
  } catch {
    disabled = true;
    bridgeStream = null;
  }
}

const toolStartedAt = new Map();
const latestAssistantBySession = new Map();
const seenTaskBySession = new Set();

function truncate(str, max) {
  if (typeof str !== "string") return "";
  if (str.length <= max) return str;
  return str.slice(0, max) + "...";
}

function safeStringify(value, max = 4000) {
  try {
    if (value === undefined || value === null) return "";
    if (typeof value === "string") return truncate(value, max);
    return truncate(JSON.stringify(value), max);
  } catch {
    return truncate(String(value ?? ""), max);
  }
}

function trimArgs(args) {
  try {
    if (!args || typeof args !== "object" || Array.isArray(args)) return undefined;
    const out = {};
    let count = 0;
    for (const [k, v] of Object.entries(args)) {
      if (++count > 24) break;
      if (typeof v === "string") {
        out[k] = truncate(v, 1000);
      } else if (typeof v === "number" || typeof v === "boolean" || v === null) {
        out[k] = v;
      } else {
        out[k] = safeStringify(v, 500);
      }
    }
    return out;
  } catch {
    return undefined;
  }
}

function textFromContent(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .filter((block) => block && block.type === "text" && typeof block.text === "string")
    .map((block) => block.text)
    .filter(Boolean)
    .join("\n");
}

function getHeader(agent) {
  return agent && agent.session && agent.session.header;
}

function isSubagentHeader(hdr) {
  return Boolean(hdr && (hdr.origin === "subagent" || hdr.parentSession));
}

const MAX_PIPE_RECORD_BYTES = 4096;
const MAX_BUFFERED_BYTES = 16 * 1024;
const PIPE_STALL_TIMEOUT_MS = 500;

function emitRecord(rec) {
  if (disabled || !bridgeStream || bridgeStream.destroyed) return;
  try {
    // Bounded non-blocking delivery: drop observability event under backpressure so dsh never stalls.
    if (bridgeStream.writableLength >= MAX_BUFFERED_BYTES) return;
    let line = JSON.stringify(rec) + "\n";
    if (Buffer.byteLength(line, "utf8") > MAX_PIPE_RECORD_BYTES) {
      const compact = { ...rec };
      if (typeof compact.output === "string") compact.output = truncate(compact.output, 1200);
      if (typeof compact.text === "string") compact.text = truncate(compact.text, 1200);
      if (typeof compact.summary === "string") compact.summary = truncate(compact.summary, 600);
      if (compact.args) delete compact.args;
      line = JSON.stringify(compact) + "\n";
      if (Buffer.byteLength(line, "utf8") > MAX_PIPE_RECORD_BYTES) {
        if (typeof compact.output === "string") compact.output = truncate(compact.output, 256);
        if (typeof compact.text === "string") compact.text = truncate(compact.text, 256);
        line = JSON.stringify(compact) + "\n";
      }
    }
    bridgeStream.write(line, "utf8");
    if (bridgeStream.writableLength > 0 && !stallTimer) {
      stallTimer = setTimeout(() => {
        disabled = true;
        stallTimer = null;
        try { bridgeStream.destroy(); } catch {}
      }, PIPE_STALL_TIMEOUT_MS);
      if (typeof stallTimer.unref === "function") stallTimer.unref();
    }
  } catch {
    disabled = true;
    clearStallTimer();
  }
}

function fire(agent, event, extra = {}) {
  try {
    if (disabled) return;
    const hdr = getHeader(agent);
    if (!isSubagentHeader(hdr)) return;
    const sid = hdr.id ? String(hdr.id) : "";
    if (!sid) return;
    emitRecord({
      event,
      session_id: sid,
      parent_session_id: hdr.parentSession ? String(hdr.parentSession) : "",
      origin: hdr.origin ? String(hdr.origin) : "subagent",
      title: truncate(String(hdr.title || hdr.name || hdr.label || ""), 140),
      model: String((agent && agent.options && agent.options.model) || hdr.model || ""),
      ts: Date.now(),
      ...extra,
    });
  } catch {}
}

export function apply(ctx) {
  try {
    if (disabled || !ctx || typeof ctx.on !== "function") return;

    ctx.on("agent/session-start", ({ agent, source } = {}) => {
      fire(agent, "session_start", { source: source ? String(source) : "" });
    });

    ctx.on("agent/inbox/claimed", ({ agent, message } = {}) => {
      try {
        const hdr = getHeader(agent);
        if (!isSubagentHeader(hdr) || !hdr.id) return;
        const sid = String(hdr.id);
        if (seenTaskBySession.has(sid)) return;
        if (message && message.source && message.source.kind === "user") {
          const text = truncate(textFromContent(message.content).trim(), 400);
          if (text) {
            if (seenTaskBySession.size > 256) seenTaskBySession.clear();
            seenTaskBySession.add(sid);
            fire(agent, "task", { task: text });
          }
        }
      } catch {}
    });

    ctx.on("tools/pre-execute", (execution, next) => {
      try {
        const agent = execution && execution.agent;
        if (isSubagentHeader(getHeader(agent))) {
          const callId = execution && execution.callId ? String(execution.callId) : "";
          if (callId) {
            if (toolStartedAt.size > 512) toolStartedAt.clear();
            toolStartedAt.set(callId, Date.now());
          }
          fire(agent, "tool_call", {
            tool_name: (execution && execution.name) || "tool",
            call_id: callId,
            args: trimArgs(execution && execution.arguments),
          });
        }
      } catch {}
      return next();
    });

    ctx.on("tools/post-execute", (execution, result, next) => {
      try {
        const agent = execution && execution.agent;
        if (isSubagentHeader(getHeader(agent))) {
          const callId = execution && execution.callId ? String(execution.callId) : "";
          const startedAt = callId ? toolStartedAt.get(callId) : undefined;
          if (callId) toolStartedAt.delete(callId);
          const isError = Boolean(result && result.isError);
          const rawOut = isError ? result.error : (result && (result.value ?? result.content));
          fire(agent, "tool_result", {
            tool_name: (execution && execution.name) || "tool",
            call_id: callId,
            is_error: isError,
            output: safeStringify(rawOut, 8000),
            duration_ms: startedAt ? Math.max(0, Date.now() - startedAt) : 0,
          });
        }
      } catch {}
      return next();
    });

    ctx.on("session/event", (session, event) => {
      try {
        if (disabled || !session || !isSubagentHeader(session.header) || !event) return;
        if (event.type !== "assistant/message") return;
        const sid = session.header.id ? String(session.header.id) : "";
        if (!sid) return;
        const msg = event.data && event.data.message;
        const text = truncate(textFromContent(msg && msg.content).trim(), 4000);
        if (!text) return;
        if (latestAssistantBySession.size > 256) latestAssistantBySession.clear();
        latestAssistantBySession.set(sid, text);
        emitRecord({
          event: "assistant_message",
          session_id: sid,
          parent_session_id: session.header.parentSession ? String(session.header.parentSession) : "",
          origin: session.header.origin ? String(session.header.origin) : "subagent",
          title: truncate(String(session.header.title || session.header.name || ""), 140),
          model: String(session.header.model || ""),
          text,
          ts: Date.now(),
        });
      } catch {}
    });

    ctx.on("agent/turn-stopping", ({ agent } = {}) => {
      const hdr = getHeader(agent);
      const sid = hdr && hdr.id ? String(hdr.id) : "";
      fire(agent, "turn_stopping", {
        summary: truncate((sid && latestAssistantBySession.get(sid)) || "", 1000),
      });
    });

    ctx.on("agent/error", ({ agent, error } = {}) => {
      fire(agent, "error", {
        error: truncate((error && error.message) ? String(error.message) : safeStringify(error, 1000), 1000),
      });
    });

    ctx.on("agent/disposed", ({ agent } = {}) => {
      const hdr = getHeader(agent);
      const sid = hdr && hdr.id ? String(hdr.id) : "";
      fire(agent, "disposed", {
        summary: truncate((sid && latestAssistantBySession.get(sid)) || "", 1000),
      });
      if (sid) {
        latestAssistantBySession.delete(sid);
        seenTaskBySession.delete(sid);
      }
    });
  } catch {}
}
