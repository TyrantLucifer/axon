import type { SubagentRun, SubagentStatus } from "../types";

export const SUBAGENT_STATUS_LABELS: Record<SubagentStatus, string> = {
  starting: "启动中",
  running: "运行中",
  deferred: "排队等待",
  retry_wait: "排队等待",
  requires_action: "等待确认",
  completed: "已完成",
  failed: "失败",
  cancelled: "已取消",
  unknown: "观测中断",
};

export const TERMINAL_SUBAGENT_STATUSES: ReadonlySet<SubagentStatus> = new Set([
  "completed",
  "failed",
  "cancelled",
  "unknown",
]);

export function isSubagentTerminal(status: SubagentStatus): boolean {
  return TERMINAL_SUBAGENT_STATUSES.has(status);
}

export function isSubagentActive(status: SubagentStatus): boolean {
  return !TERMINAL_SUBAGENT_STATUSES.has(status);
}

export function isSubagentReadOnly(run: SubagentRun): boolean {
  if (typeof run.read_only === "boolean") return run.read_only;
  return run.kind === "native";
}

export function canOpenChildSession(run: SubagentRun): boolean {
  return (
    run.kind === "managed_session" &&
    Boolean(run.child_session_id && run.child_session_id.trim()) &&
    !run.read_only
  );
}

export function normalizeEngineKey(engine?: string): string {
  const raw = (engine || "").trim().toLowerCase();
  if (raw === "dsh" || raw === "deepseek-harness") return "deepseek";
  if (raw === "antigravity") return "agy";
  if (raw === "gemini-cli") return "gemini";
  if (raw === "claude-code") return "claude";
  return raw || "agent";
}

export function getEngineDisplayName(engine?: string): string {
  const key = normalizeEngineKey(engine);
  switch (key) {
    case "claude":
      return "Claude";
    case "codex":
      return "Codex";
    case "gemini":
      return "Gemini";
    case "agy":
      return "Antigravity";
    case "deepseek":
      return "DeepSeek";
    case "pi":
      return "Pi";
    default:
      return engine || "Agent";
  }
}

export function formatSubagentDuration(ms?: number): string {
  if (!ms || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  if (ms < 59_950) return `${(ms / 1000).toFixed(1)}s`;
  const totalSec = Math.max(60, Math.round(ms / 1000));
  if (totalSec < 3600) {
    const m = Math.floor(totalSec / 60);
    const s = totalSec % 60;
    return s === 0 ? `${m}min` : `${m}min ${s}s`;
  }
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  return m === 0 ? `${h}h` : `${h}h ${m}m`;
}

export function shortSubagentModel(model?: string): string {
  if (!model) return "";
  const cleaned = model.trim();
  if (!cleaned) return "";
  if (cleaned.length <= 28) return cleaned;
  return `${cleaned.slice(0, 26)}…`;
}

export function getSubagentDisplayTitle(run: SubagentRun): string {
  if (run.title && run.title.trim()) return run.title.trim();
  if (run.task && run.task.trim()) {
    const firstLine = run.task.trim().replace(/\s+/g, " ");
    return firstLine.length > 90 ? `${firstLine.slice(0, 89)}…` : firstLine;
  }
  return run.child_session_id || run.native_id || run.run_id;
}

export function mergeSubagentRunLists(
  existing?: SubagentRun[],
  incoming?: SubagentRun[]
): SubagentRun[] | undefined {
  if (!existing?.length && !incoming?.length) return undefined;
  const result: SubagentRun[] = [];
  const byId = new Map<string, number>();

  const upsert = (run: SubagentRun) => {
    const idx = byId.get(run.run_id);
    if (idx === undefined) {
      byId.set(run.run_id, result.length);
      result.push(run);
    } else if (
      typeof run.revision !== "number" ||
      typeof result[idx].revision !== "number" ||
      run.revision >= result[idx].revision
    ) {
      result[idx] = run;
    }
  };

  if (existing) {
    for (const r of existing) upsert(r);
  }
  if (incoming) {
    for (const r of incoming) upsert(r);
  }
  return result.length > 0 ? result : undefined;
}
