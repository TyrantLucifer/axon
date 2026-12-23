import type {
  CanonicalEvent,
  ChatAttachment,
  DecisionCard,
  SubagentRun,
  SubagentStatus,
  TurnIndexItem,
} from "../types";
import type { ToolCallItem } from "../components/ToolCallGroup";
import type { TimelineBlock } from "./exportSession";

const SURFACE_CN: Record<string, string> = {
  web: "网页端",
  feishu: "飞书",
  "feishu-inbox": "飞书分诊",
  scheduler: "定时任务",
  tui: "终端",
  super_callback: "系统回调",
  super_router: "中枢主脑",
  delegation: "专家委派",
};

const VALID_SUBAGENT_STATUSES: ReadonlySet<string> = new Set<SubagentStatus>([
  "starting",
  "running",
  "deferred",
  "retry_wait",
  "requires_action",
  "completed",
  "failed",
  "cancelled",
  "unknown",
]);

export interface SubagentLocation {
  blockIdx: number;
  attachedToolCallID?: string;
}

export interface ToolCallLocation {
  blockIdx: number;
  itemIdx: number;
}

export interface TimelineBuildState {
  blocks: TimelineBlock[];
  decisionIndex: Map<string, number>;
  subagentIndex: Map<string, SubagentLocation>;
  toolCallIndex: Map<string, ToolCallLocation>;
  pendingSubagentsByCallID: Map<string, string[]>;
  subagentDelegationKeys: Set<string>;
  delegationNoticeIndex: Map<string, number[]>;
  sourceEvents: CanonicalEvent[];
  sourceLength: number;
}

interface TimelineMutableContext {
  blocks: TimelineBlock[];
  decisionIndex: Map<string, number>;
  subagentIndex: Map<string, SubagentLocation>;
  toolCallIndex: Map<string, ToolCallLocation>;
  pendingSubagentsByCallID: Map<string, string[]>;
  subagentDelegationKeys: Set<string>;
  delegationNoticeIndex: Map<string, number[]>;
}

function createEmptyContext(): TimelineMutableContext {
  return {
    blocks: [],
    decisionIndex: new Map<string, number>(),
    subagentIndex: new Map<string, SubagentLocation>(),
    toolCallIndex: new Map<string, ToolCallLocation>(),
    pendingSubagentsByCallID: new Map<string, string[]>(),
    subagentDelegationKeys: new Set<string>(),
    delegationNoticeIndex: new Map<string, number[]>(),
  };
}

function cloneContextFromState(prev: TimelineBuildState): TimelineMutableContext {
  const pending = new Map<string, string[]>();
  for (const [k, v] of prev.pendingSubagentsByCallID) {
    pending.set(k, v.slice());
  }
  const notices = new Map<string, number[]>();
  for (const [k, v] of prev.delegationNoticeIndex) {
    notices.set(k, v.slice());
  }
  return {
    blocks: prev.blocks.slice(),
    decisionIndex: new Map(prev.decisionIndex),
    subagentIndex: new Map(prev.subagentIndex),
    toolCallIndex: new Map(prev.toolCallIndex),
    pendingSubagentsByCallID: pending,
    subagentDelegationKeys: new Set(prev.subagentDelegationKeys),
    delegationNoticeIndex: notices,
  };
}

function delegationKeysFor(delegationId?: string, childSessionId?: string): string[] {
  const keys: string[] = [];
  if (delegationId) keys.push(`dlg:${delegationId}`);
  if (childSessionId) keys.push(`child:${childSessionId}`);
  return keys;
}

function removeBlockAt(ctx: TimelineMutableContext, removeIdx: number): void {
  if (removeIdx < 0 || removeIdx >= ctx.blocks.length) return;
  ctx.blocks.splice(removeIdx, 1);

  for (const [id, idx] of ctx.decisionIndex) {
    if (idx === removeIdx) {
      ctx.decisionIndex.delete(id);
    } else if (idx > removeIdx) {
      ctx.decisionIndex.set(id, idx - 1);
    }
  }

  for (const [runId, loc] of ctx.subagentIndex) {
    if (loc.blockIdx > removeIdx) {
      ctx.subagentIndex.set(runId, { ...loc, blockIdx: loc.blockIdx - 1 });
    }
  }

  for (const [callId, loc] of ctx.toolCallIndex) {
    if (loc.blockIdx > removeIdx) {
      ctx.toolCallIndex.set(callId, { ...loc, blockIdx: loc.blockIdx - 1 });
    }
  }

  for (const [key, indices] of ctx.delegationNoticeIndex) {
    const nextIndices: number[] = [];
    for (const idx of indices) {
      if (idx === removeIdx) continue;
      nextIndices.push(idx > removeIdx ? idx - 1 : idx);
    }
    if (nextIndices.length > 0) {
      ctx.delegationNoticeIndex.set(key, nextIndices);
    } else {
      ctx.delegationNoticeIndex.delete(key);
    }
  }
}

function parseSubagentLifecycle(
  ev: CanonicalEvent
): { run: SubagentRun; hasExplicitRevision: boolean } | null {
  const p = ev.payload ?? {};
  const runId = typeof p.run_id === "string" ? p.run_id.trim() : "";
  if (!runId) return null;

  const hasExplicitRevision =
    typeof p.revision === "number" && Number.isFinite(p.revision);
  const rawStatus = typeof p.status === "string" ? p.status.trim() : "";
  const status: SubagentStatus = VALID_SUBAGENT_STATUSES.has(rawStatus)
    ? (rawStatus as SubagentStatus)
    : "unknown";

  const optStr = (v: unknown): string | undefined =>
    typeof v === "string" && v.trim() ? v.trim() : undefined;
  const optNum = (v: unknown): number | undefined =>
    typeof v === "number" && Number.isFinite(v) ? v : undefined;

  const run: SubagentRun = {
    run_id: runId,
    parent_session_id:
      optStr(p.parent_session_id) || ev.session_id,
    parent_run_id: optStr(p.parent_run_id),
    parent_call_id: optStr(p.parent_call_id),
    kind: p.kind === "managed_session" ? "managed_session" : "native",
    engine: optStr(p.engine) || ev.worker || "agent",
    native_id: optStr(p.native_id),
    child_session_id: optStr(p.child_session_id),
    delegation_id: optStr(p.delegation_id),
    revision: hasExplicitRevision ? (p.revision as number) : 0,
    model: optStr(p.model),
    title: typeof p.title === "string" && p.title ? p.title : undefined,
    task: typeof p.task === "string" && p.task ? p.task : undefined,
    status,
    latest_step:
      typeof p.latest_step === "string" && p.latest_step
        ? p.latest_step
        : undefined,
    step_count: optNum(p.step_count),
    detail_seq: optNum(p.detail_seq),
    truncated: typeof p.truncated === "boolean" ? p.truncated : undefined,
    duration_ms: optNum(p.duration_ms),
    summary: typeof p.summary === "string" && p.summary ? p.summary : undefined,
    error: typeof p.error === "string" && p.error ? p.error : undefined,
    depth: optNum(p.depth),
    read_only: typeof p.read_only === "boolean" ? p.read_only : undefined,
    observed_at: optStr(p.observed_at) || ev.timestamp,
  };

  return { run, hasExplicitRevision };
}

function shouldApplySubagentRevision(
  existing: SubagentRun,
  incoming: SubagentRun,
  hasExplicitRevision: boolean
): boolean {
  if (!hasExplicitRevision) return true;
  if (typeof existing.revision !== "number" || !Number.isFinite(existing.revision)) {
    return true;
  }
  return incoming.revision >= existing.revision;
}

function mergeSubagentRun(existing: SubagentRun, incoming: SubagentRun): SubagentRun {
  return {
    ...existing,
    ...incoming,
    title: incoming.title || existing.title,
    task: incoming.task || existing.task,
    model: incoming.model || existing.model,
    parent_call_id: incoming.parent_call_id || existing.parent_call_id,
    parent_run_id: incoming.parent_run_id || existing.parent_run_id,
    native_id: incoming.native_id || existing.native_id,
    child_session_id: incoming.child_session_id || existing.child_session_id,
    delegation_id: incoming.delegation_id || existing.delegation_id,
    revision:
      incoming.revision > 0 || existing.revision === 0
        ? incoming.revision
        : existing.revision,
  };
}

function addPendingSubagent(
  ctx: TimelineMutableContext,
  callId: string,
  runId: string
): void {
  const list = ctx.pendingSubagentsByCallID.get(callId);
  if (!list) {
    ctx.pendingSubagentsByCallID.set(callId, [runId]);
  } else if (!list.includes(runId)) {
    list.push(runId);
  }
}

function removePendingSubagent(
  ctx: TimelineMutableContext,
  callId: string,
  runId: string
): void {
  const list = ctx.pendingSubagentsByCallID.get(callId);
  if (!list) return;
  const next = list.filter((id) => id !== runId);
  if (next.length > 0) {
    ctx.pendingSubagentsByCallID.set(callId, next);
  } else {
    ctx.pendingSubagentsByCallID.delete(callId);
  }
}

function attachRunToToolCall(
  ctx: TimelineMutableContext,
  callId: string,
  incoming: SubagentRun,
  hasExplicitRevision: boolean
): boolean {
  const toolLoc = ctx.toolCallIndex.get(callId);
  if (!toolLoc) return false;
  const block = ctx.blocks[toolLoc.blockIdx];
  if (!block || block.kind !== "tools") return false;
  const item = block.items[toolLoc.itemIdx];
  if (!item) return false;

  const existingList = item.subagents ?? [];
  const existingIdx = existingList.findIndex((r) => r.run_id === incoming.run_id);
  let nextSubagents: SubagentRun[];

  if (existingIdx >= 0) {
    const prevRun = existingList[existingIdx];
    if (!shouldApplySubagentRevision(prevRun, incoming, hasExplicitRevision)) {
      return false;
    }
    const merged = mergeSubagentRun(prevRun, incoming);
    nextSubagents = existingList.slice();
    nextSubagents[existingIdx] = merged;
  } else {
    nextSubagents = [...existingList, incoming];
  }

  // Always shallow-clone the tools block, items array, and target ToolCallItem
  // so React.memo consumers observe the new reference cleanly.
  const nextItems = block.items.slice();
  nextItems[toolLoc.itemIdx] = {
    ...item,
    subagents: nextSubagents,
  };
  ctx.blocks[toolLoc.blockIdx] = {
    ...block,
    items: nextItems,
  };
  ctx.subagentIndex.set(incoming.run_id, {
    blockIdx: toolLoc.blockIdx,
    attachedToolCallID: callId,
  });
  return true;
}

function applyEventToTimeline(
  ctx: TimelineMutableContext,
  ev: CanonicalEvent,
  immutableCopyTail: boolean
): void {
  const p = ev.payload ?? {};

  // Child stream events are routed to NativeSubLog/child session and never render in parent timeline.
  if (ev.type === "subagent.event") {
    return;
  }

  if (ev.type === "subagent.lifecycle") {
    const parsed = parseSubagentLifecycle(ev);
    if (!parsed) return;
    const { run, hasExplicitRevision } = parsed;

    // Deduplicate against legacy delegation system.notice events sharing delegation_id / child_session_id.
    const dKeys = delegationKeysFor(run.delegation_id, run.child_session_id);
    if (dKeys.length > 0) {
      const toRemove = new Set<number>();
      for (const dk of dKeys) {
        ctx.subagentDelegationKeys.add(dk);
        const noticeIdxs = ctx.delegationNoticeIndex.get(dk);
        if (noticeIdxs) {
          for (const idx of noticeIdxs) {
            toRemove.add(idx);
          }
          ctx.delegationNoticeIndex.delete(dk);
        }
      }
      if (toRemove.size > 0) {
        const sortedDesc = Array.from(toRemove).sort((a, b) => b - a);
        for (const idx of sortedDesc) {
          removeBlockAt(ctx, idx);
        }
      }
    }

    const existingLoc = ctx.subagentIndex.get(run.run_id);
    if (existingLoc) {
      if (existingLoc.attachedToolCallID) {
        attachRunToToolCall(
          ctx,
          existingLoc.attachedToolCallID,
          run,
          hasExplicitRevision
        );
        return;
      }

      const prevBlock = ctx.blocks[existingLoc.blockIdx];
      if (prevBlock && prevBlock.kind === "subagent") {
        if (!shouldApplySubagentRevision(prevBlock.run, run, hasExplicitRevision)) {
          return;
        }
        const merged = mergeSubagentRun(prevBlock.run, run);
        if (merged.parent_call_id && ctx.toolCallIndex.has(merged.parent_call_id)) {
          removePendingSubagent(ctx, merged.parent_call_id, merged.run_id);
          const standaloneIdx = existingLoc.blockIdx;
          if (attachRunToToolCall(ctx, merged.parent_call_id, merged, false)) {
            removeBlockAt(ctx, standaloneIdx);
            const finalToolLoc = ctx.toolCallIndex.get(merged.parent_call_id);
            if (finalToolLoc) {
              ctx.subagentIndex.set(merged.run_id, {
                blockIdx: finalToolLoc.blockIdx,
                attachedToolCallID: merged.parent_call_id,
              });
            }
          }
          return;
        }

        // Shallow-clone standalone subagent block so React.memo re-renders.
        ctx.blocks[existingLoc.blockIdx] = {
          ...prevBlock,
          run: merged,
          seq: Math.max(prevBlock.seq, ev.seq),
        };
        if (merged.parent_call_id) {
          addPendingSubagent(ctx, merged.parent_call_id, merged.run_id);
        }
        return;
      }
    }

    // New subagent run: attach directly if parent_call_id already exists in toolCallIndex.
    if (run.parent_call_id && ctx.toolCallIndex.has(run.parent_call_id)) {
      attachRunToToolCall(ctx, run.parent_call_id, run, hasExplicitRevision);
      return;
    }

    // Otherwise emit a standalone subagent block (and remember unmatched parent_call_id for later attachment).
    const nextIdx = ctx.blocks.length;
    ctx.blocks.push({
      key: `subagent-${run.run_id}`,
      kind: "subagent",
      run,
      seq: ev.seq,
    });
    ctx.subagentIndex.set(run.run_id, { blockIdx: nextIdx });
    if (run.parent_call_id) {
      addPendingSubagent(ctx, run.parent_call_id, run.run_id);
    }
    return;
  }

  if (ev.type === "decision.card") {
    const card = p as unknown as DecisionCard;
    if (card && card.id) {
      const existingIdx = ctx.decisionIndex.get(card.id);
      const nextBlock: TimelineBlock = {
        key: `dec-${card.id}`,
        kind: "decision",
        card,
        seq: ev.seq,
      };
      if (existingIdx !== undefined) {
        ctx.blocks[existingIdx] = nextBlock;
      } else {
        ctx.decisionIndex.set(card.id, ctx.blocks.length);
        ctx.blocks.push(nextBlock);
      }
    }
    return;
  }

  if (ev.type === "decision.updated") {
    const card = p as unknown as DecisionCard;
    if (card && card.id) {
      const existingIdx = ctx.decisionIndex.get(card.id);
      if (existingIdx !== undefined) {
        const prev = ctx.blocks[existingIdx];
        if (prev && prev.kind === "decision") {
          ctx.blocks[existingIdx] = { ...prev, card: { ...prev.card, ...card } };
        }
      }
    }
    return;
  }

  if (ev.type === "worker.delta") {
    const delta = String(p.delta ?? "");
    if (!delta) return;
    const lastIdx = ctx.blocks.length - 1;
    const prev = lastIdx >= 0 ? ctx.blocks[lastIdx] : undefined;
    const workerName = ev.worker || "agent";
    if (prev && prev.kind === "agent" && prev.worker === workerName) {
      if (immutableCopyTail) {
        ctx.blocks[lastIdx] = {
          ...prev,
          markdown: prev.markdown + delta,
          seqs: [...prev.seqs, ev.seq],
          edited: prev.edited || Boolean(p.edited),
        };
      } else {
        prev.markdown += delta;
        prev.seqs.push(ev.seq);
        if (p.edited) prev.edited = true;
      }
      return;
    }
    ctx.blocks.push({
      key: `ev-${ev.seq}`,
      kind: "agent",
      worker: workerName,
      seq: ev.seq,
      seqs: [ev.seq],
      markdown: delta,
      timestamp: ev.timestamp,
      edited: Boolean(p.edited),
    });
    return;
  }

  if (ev.type === "worker.tool_call" || ev.type === "worker.tool_result") {
    const callId =
      typeof p.call_id === "string" && p.call_id.trim()
        ? p.call_id.trim()
        : p.call_id
        ? String(p.call_id)
        : undefined;
    const item: ToolCallItem = {
      seq: ev.seq,
      kind: ev.type === "worker.tool_call" ? "call" : "result",
      worker: ev.worker || "worker",
      call_id: callId,
      tool: String(p.tool ?? "tool"),
      category: p.category ? String(p.category) : undefined,
      title: p.title ? String(p.title) : undefined,
      summary: p.summary ? String(p.summary) : undefined,
      command: p.command ? String(p.command) : undefined,
      path: p.path ? String(p.path) : undefined,
      args:
        p.args && typeof p.args === "object"
          ? (p.args as Record<string, unknown>)
          : undefined,
      output: p.output !== undefined ? String(p.output) : undefined,
      status: p.status ? String(p.status) : undefined,
      exit_code: typeof p.exit_code === "number" ? p.exit_code : undefined,
      duration_ms:
        typeof p.duration_ms === "number" ? p.duration_ms : undefined,
      is_partial: Boolean(p.is_partial),
      raw:
        !p.command && !p.output && !p.path && !p.args
          ? JSON.stringify(p, null, 2)
          : undefined,
    };

    const lastIdx = ctx.blocks.length - 1;
    const prev = lastIdx >= 0 ? ctx.blocks[lastIdx] : undefined;
    let insertedBlockIdx: number;
    let insertedItemIdx: number;

    if (prev && prev.kind === "tools") {
      insertedBlockIdx = lastIdx;
      insertedItemIdx = prev.items.length;
      if (immutableCopyTail) {
        ctx.blocks[lastIdx] = {
          ...prev,
          items: [...prev.items, item],
        };
      } else {
        prev.items.push(item);
      }
    } else {
      insertedBlockIdx = ctx.blocks.length;
      insertedItemIdx = 0;
      ctx.blocks.push({
        key: `tools-${ev.seq}`,
        kind: "tools",
        items: [item],
      });
    }

    if (callId) {
      if (!ctx.toolCallIndex.has(callId)) {
        ctx.toolCallIndex.set(callId, {
          blockIdx: insertedBlockIdx,
          itemIdx: insertedItemIdx,
        });
      }

      // If any subagent.lifecycle snapshots arrived BEFORE this tool_call, migrate them now.
      const pendingRunIds = ctx.pendingSubagentsByCallID.get(callId);
      if (pendingRunIds && pendingRunIds.length > 0) {
        ctx.pendingSubagentsByCallID.delete(callId);
        const collectedRuns: SubagentRun[] = [];
        const standaloneIdxsToRemove: number[] = [];

        for (const runId of pendingRunIds) {
          const loc = ctx.subagentIndex.get(runId);
          if (!loc || loc.attachedToolCallID) continue;
          const b = ctx.blocks[loc.blockIdx];
          if (b && b.kind === "subagent") {
            collectedRuns.push(b.run);
            standaloneIdxsToRemove.push(loc.blockIdx);
          }
        }

        for (const run of collectedRuns) {
          attachRunToToolCall(ctx, callId, run, false);
        }

        if (standaloneIdxsToRemove.length > 0) {
          standaloneIdxsToRemove.sort((a, b) => b - a);
          for (const bIdx of standaloneIdxsToRemove) {
            removeBlockAt(ctx, bIdx);
          }
          const finalToolLoc = ctx.toolCallIndex.get(callId);
          if (finalToolLoc) {
            for (const run of collectedRuns) {
              ctx.subagentIndex.set(run.run_id, {
                blockIdx: finalToolLoc.blockIdx,
                attachedToolCallID: callId,
              });
            }
          }
        }
      }
    }
    return;
  }

  if (ev.type === "worker.media") {
    const path = String(p.path ?? "").trim();
    if (!path) return;
    const rawKind = String(p.kind ?? "image").toLowerCase();
    const mediaKind: "image" | "video" | "audio" =
      rawKind === "video" ? "video" : rawKind === "audio" ? "audio" : "image";
    ctx.blocks.push({
      key: `media-${ev.seq}-${String(p.media_id ?? path)}`,
      kind: "media",
      worker: ev.worker || "agent",
      seq: ev.seq,
      mediaKind,
      path,
      title: p.title ? String(p.title) : undefined,
      prompt: p.prompt ? String(p.prompt) : undefined,
    });
    return;
  }

  if (ev.type === "user.message") {
    const surf = ev.source_surface || "web";
    const txt = String(p.text ?? "");
    if (
      surf === "super_callback" ||
      txt.trimStart().startsWith("[系统汇聚回调") ||
      txt.trimStart().startsWith("[后台专家")
    ) {
      const firstLine = txt.trim().split("\n")[0] || "系统批次汇聚回调";
      ctx.blocks.push({
        key: `ev-${ev.seq}`,
        kind: "notice",
        text: `📥 ${firstLine}`,
        seq: ev.seq,
      });
      return;
    }
    const label = surf.startsWith("imported:")
      ? `导入自 ${surf.slice(9)}`
      : SURFACE_CN[surf] || surf;
    const rawAtts = Array.isArray(p.attachments)
      ? (p.attachments as ChatAttachment[]).filter(
          (a) => a && typeof a.path === "string" && a.path.length > 0
        )
      : undefined;
    ctx.blocks.push({
      key: `ev-${ev.seq}`,
      kind: "user",
      surface: label,
      seq: ev.seq,
      text: txt,
      attachments: rawAtts && rawAtts.length > 0 ? rawAtts : undefined,
      timestamp: ev.timestamp,
      edited: Boolean(p.edited),
    });
    return;
  }

  if (ev.type === "worker.switched") {
    ctx.blocks.push({
      key: `ev-${ev.seq}`,
      kind: "switch",
      from: String(p.from ?? "?"),
      to: String(p.to ?? "?"),
      seq: ev.seq,
    });
    return;
  }

  if (ev.type === "system.notice") {
    const msg = String(p.message ?? "");
    if (
      !msg ||
      msg === "turn completed" ||
      msg.startsWith("turn completed (") ||
      msg.startsWith("session created")
    ) {
      return;
    }

    const childSessionId =
      typeof p.child_session_id === "string" && p.child_session_id.trim()
        ? p.child_session_id.trim()
        : undefined;
    const delegationId =
      typeof p.delegation_id === "string" && p.delegation_id.trim()
        ? p.delegation_id.trim()
        : undefined;

    if (delegationId && childSessionId) {
      const dKeys = delegationKeysFor(delegationId, childSessionId);
      if (dKeys.some((dk) => ctx.subagentDelegationKeys.has(dk))) {
        return;
      }
      const noticeIdx = ctx.blocks.length;
      for (const dk of dKeys) {
        const list = ctx.delegationNoticeIndex.get(dk);
        if (list) {
          list.push(noticeIdx);
        } else {
          ctx.delegationNoticeIndex.set(dk, [noticeIdx]);
        }
      }
    }

    ctx.blocks.push({
      key: `ev-${ev.seq}`,
      kind: "notice",
      text: msg === "turn interrupted" ? "已打断当前执行" : msg,
      seq: ev.seq,
      childSessionId,
      delegationId,
      presetName:
        typeof p.preset_name === "string" && p.preset_name
          ? p.preset_name
          : undefined,
      presetAvatar:
        typeof p.preset_avatar === "string" && p.preset_avatar
          ? p.preset_avatar
          : undefined,
      delegationStatus:
        typeof p.status === "string" && p.status ? p.status : undefined,
    });
  }
}

export function buildTimeline(events: CanonicalEvent[]): TimelineBlock[] {
  const ctx = createEmptyContext();
  for (const ev of events) {
    applyEventToTimeline(ctx, ev, false);
  }
  return ctx.blocks;
}

/**
 * Incrementally updates a previously built timeline when `events` is a pure tail-append
 * of the previous event list, preserving object identity for all untouched historical blocks
 * so React.memo rows skip reconciliation in O(1). Falls back to a full rebuild on prepend/edit/reset.
 */
export function buildTimelineIncremental(
  prev: TimelineBuildState | null,
  events: CanonicalEvent[]
): TimelineBuildState {
  let canAppend =
    prev !== null &&
    prev.sourceLength > 0 &&
    events.length >= prev.sourceLength;

  if (canAppend && prev) {
    // Verify full prefix reference identity so in-place edits of middle messages
    // always trigger a clean rebuild instead of returning a stale cached timeline.
    for (let i = 0; i < prev.sourceLength; i++) {
      if (events[i] !== prev.sourceEvents[i]) {
        canAppend = false;
        break;
      }
    }
  }

  if (canAppend && prev) {
    if (events.length === prev.sourceLength) {
      return prev;
    }
    const ctx = cloneContextFromState(prev);
    for (let i = prev.sourceLength; i < events.length; i++) {
      applyEventToTimeline(ctx, events[i], true);
    }
    return {
      ...ctx,
      sourceEvents: events,
      sourceLength: events.length,
    };
  }

  const ctx = createEmptyContext();
  for (const ev of events) {
    applyEventToTimeline(ctx, ev, false);
  }
  return {
    ...ctx,
    sourceEvents: events,
    sourceLength: events.length,
  };
}

/**
 * Appends any newly received user.message events into the full-session turn index
 * without duplicating already indexed seqs.
 */
export function appendTurnIndexFromEvents(
  prev: TurnIndexItem[],
  incoming: CanonicalEvent[]
): TurnIndexItem[] {
  let next: TurnIndexItem[] | null = null;
  let seen: Set<number> | null = null;

  for (const ev of incoming) {
    if (ev.type !== "user.message") continue;
    const p = ev.payload ?? {};
    const surf = ev.source_surface || "web";
    const txt = String(p.text ?? "");
    if (
      surf === "super_callback" ||
      txt.trimStart().startsWith("[系统汇聚回调") ||
      txt.trimStart().startsWith("[后台专家")
    ) {
      continue;
    }
    if (!seen) {
      seen = new Set(prev.map((item) => item.seq));
    }
    if (seen.has(ev.seq)) continue;
    seen.add(ev.seq);
    if (!next) {
      next = [...prev];
    }
    const compact = txt.replace(/\s+/g, " ").trim();
    const hasAtts = Array.isArray(p.attachments) && p.attachments.length > 0;
    const preview = compact
      ? compact.length > 80
        ? compact.slice(0, 80) + "…"
        : compact
      : hasAtts
      ? "(附件消息)"
      : "(空消息)";
    next.push({
      seq: ev.seq,
      index: next.length + 1,
      preview,
      timestamp: ev.timestamp,
    });
  }

  return next ?? prev;
}
