import test from "node:test";
import assert from "node:assert/strict";

import {
  appendTurnIndexFromEvents,
  buildTimeline,
  buildTimelineIncremental,
} from "../src/utils/timeline.ts";

test("buildTimelineIncremental preserves untouched historical block references on tail append", () => {
  const initial = [
    {
      seq: 1,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { text: "First question" },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "worker.delta",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:05Z",
      payload: { delta: "First answer" },
    },
    {
      seq: 3,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:01:00Z",
      payload: { text: "Second question" },
    },
    {
      seq: 4,
      session_id: "s1",
      type: "worker.delta",
      worker: "gemini",
      timestamp: "2026-12-20T09:01:05Z",
      payload: { delta: "Hello " },
    },
  ];

  const state1 = buildTimelineIncremental(null, initial);
  assert.equal(state1.blocks.length, 4);

  const appended = [
    ...initial,
    {
      seq: 5,
      session_id: "s1",
      type: "worker.delta",
      worker: "gemini",
      timestamp: "2026-12-20T09:01:06Z",
      payload: { delta: "world!" },
    },
  ];

  const state2 = buildTimelineIncremental(state1, appended);
  assert.equal(state2.blocks.length, 4);
  // Untouched historical blocks keep exact object identity for React.memo
  assert.strictEqual(state2.blocks[0], state1.blocks[0]);
  assert.strictEqual(state2.blocks[1], state1.blocks[1]);
  assert.strictEqual(state2.blocks[2], state1.blocks[2]);
  // Tail streaming block is immutably replaced with concatenated markdown
  assert.notStrictEqual(state2.blocks[3], state1.blocks[3]);
  assert.equal(state2.blocks[3].markdown, "Hello world!");
  assert.deepEqual(state2.blocks[3].seqs, [4, 5]);
});

test("buildTimelineIncremental rebuilds cleanly when older history is prepended", () => {
  const tailOnly = [
    {
      seq: 10,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:10:00Z",
      payload: { text: "Later question" },
    },
  ];
  const state1 = buildTimelineIncremental(null, tailOnly);
  assert.equal(state1.blocks.length, 1);

  const prepended = [
    {
      seq: 1,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { text: "Earlier question" },
    },
    ...tailOnly,
  ];
  const state2 = buildTimelineIncremental(state1, prepended);
  assert.equal(state2.blocks.length, 2);
  assert.equal(state2.blocks[0].seq, 1);
  assert.equal(state2.blocks[1].seq, 10);
});

test("buildTimelineIncremental rebuilds when a middle message is edited in place", () => {
  const events = [
    {
      seq: 1,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { text: "Turn 1" },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:01:00Z",
      payload: { text: "Original middle turn" },
    },
    {
      seq: 3,
      session_id: "s1",
      type: "worker.delta",
      worker: "gemini",
      timestamp: "2026-12-20T09:01:05Z",
      payload: { delta: "Reply" },
    },
  ];
  const state1 = buildTimelineIncremental(null, events);
  assert.equal(state1.blocks[1].text, "Original middle turn");

  // Simulate handleSaveEditUserMessage replacing index 1 while keeping boundary refs [0] and [2]
  const edited = events.map((ev) =>
    ev.seq === 2 ? { ...ev, payload: { ...ev.payload, text: "Edited middle turn", edited: true } } : ev
  );
  const state2 = buildTimelineIncremental(state1, edited);
  assert.equal(state2.blocks[1].text, "Edited middle turn");
  assert.equal(state2.blocks[1].edited, true);
});

test("buildTimeline merges decision.updated into decision.card", () => {
  const blocks = buildTimeline([
    {
      seq: 1,
      session_id: "s1",
      type: "decision.card",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { id: "d1", title: "Ship?", status: "pending" },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "decision.updated",
      timestamp: "2026-12-20T09:01:00Z",
      payload: { id: "d1", status: "resolved" },
    },
  ]);
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0].kind, "decision");
  assert.equal(blocks[0].card.title, "Ship?");
  assert.equal(blocks[0].card.status, "resolved");
});

test("appendTurnIndexFromEvents deduplicates seqs and ignores super_callback notices", () => {
  const prev = [
    {
      seq: 1,
      index: 1,
      preview: "Initial turn",
      timestamp: "2026-12-20T09:00:00Z",
    },
  ];
  const incoming = [
    {
      seq: 1,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { text: "Initial turn" },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "user.message",
      source_surface: "super_callback",
      timestamp: "2026-12-20T09:01:00Z",
      payload: { text: "[系统汇聚回调] done" },
    },
    {
      seq: 3,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:02:00Z",
      payload: { text: "", attachments: [{ id: "a1", path: "/tmp/a.png" }] },
    },
    {
      seq: 4,
      session_id: "s1",
      type: "user.message",
      source_surface: "feishu",
      timestamp: "2026-12-20T09:03:00Z",
      payload: { text: "  Follow   up\nquestion  " },
    },
  ];

  const next = appendTurnIndexFromEvents(prev, incoming);
  assert.equal(next.length, 3);
  assert.equal(next[1].seq, 3);
  assert.equal(next[1].index, 2);
  assert.equal(next[1].preview, "(附件消息)");
  assert.equal(next[2].seq, 4);
  assert.equal(next[2].index, 3);
  assert.equal(next[2].preview, "Follow up question");
});

test("buildTimelineIncremental merges standalone subagent.lifecycle by revision and preserves untouched block identity", () => {
  const initial = [
    {
      seq: 1,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { text: "Delegate review" },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:02Z",
      payload: {
        run_id: "run_1",
        parent_session_id: "s1",
        kind: "managed_session",
        engine: "codex",
        child_session_id: "sess_child_1",
        delegation_id: "dlg_1",
        revision: 2,
        title: "Review MR",
        status: "running",
        latest_step: "Reading diff",
        step_count: 2,
      },
    },
  ];

  const state1 = buildTimelineIncremental(null, initial);
  assert.equal(state1.blocks.length, 2);
  assert.equal(state1.blocks[1].kind, "subagent");
  assert.equal(state1.blocks[1].run.status, "running");
  assert.equal(state1.subagentIndex.get("run_1")?.blockIdx, 1);

  // Stale lower revision should be ignored and preserve exact block reference
  const withStale = [
    ...initial,
    {
      seq: 3,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:03Z",
      payload: {
        run_id: "run_1",
        parent_session_id: "s1",
        kind: "managed_session",
        engine: "codex",
        revision: 1,
        status: "starting",
      },
    },
  ];
  const stateStale = buildTimelineIncremental(state1, withStale);
  assert.strictEqual(stateStale.blocks[0], state1.blocks[0]);
  assert.strictEqual(stateStale.blocks[1], state1.blocks[1]);
  assert.equal(stateStale.blocks[1].run.status, "running");

  // Higher revision updates immutably (new block ref for React.memo, untouched user block unchanged)
  const withCompleted = [
    ...withStale,
    {
      seq: 4,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:10Z",
      payload: {
        run_id: "run_1",
        parent_session_id: "s1",
        kind: "managed_session",
        engine: "codex",
        revision: 3,
        status: "completed",
        summary: "LGTM with 1 minor suggestion",
        step_count: 5,
        duration_ms: 8100,
      },
    },
  ];
  const stateCompleted = buildTimelineIncremental(stateStale, withCompleted);
  assert.strictEqual(stateCompleted.blocks[0], stateStale.blocks[0]);
  assert.notStrictEqual(stateCompleted.blocks[1], stateStale.blocks[1]);
  assert.equal(stateCompleted.blocks[1].run.status, "completed");
  assert.equal(stateCompleted.blocks[1].run.title, "Review MR");
  assert.equal(stateCompleted.blocks[1].run.summary, "LGTM with 1 minor suggestion");
  assert.equal(stateCompleted.blocks[1].run.child_session_id, "sess_child_1");

  // Omitted revision always applies
  const withNoRev = [
    ...withCompleted,
    {
      seq: 5,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:11Z",
      payload: {
        run_id: "run_1",
        parent_session_id: "s1",
        kind: "managed_session",
        engine: "codex",
        status: "completed",
        summary: "Updated final summary",
      },
    },
  ];
  const stateNoRev = buildTimelineIncremental(stateCompleted, withNoRev);
  assert.notStrictEqual(stateNoRev.blocks[1], stateCompleted.blocks[1]);
  assert.equal(stateNoRev.blocks[1].run.summary, "Updated final summary");
});

test("subagent.lifecycle attaches immutably when tool_call arrives first and supports multiple runs per call_id", () => {
  const events1 = [
    {
      seq: 1,
      session_id: "s1",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-20T09:00:00Z",
      payload: { text: "Run checks" },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "worker.tool_call",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:01Z",
      payload: {
        call_id: "call_mcp_1",
        tool: "axon_invoke_agent",
        category: "mcp",
        summary: "codex review",
      },
    },
  ];
  const state1 = buildTimelineIncremental(null, events1);
  assert.equal(state1.blocks.length, 2);
  assert.deepEqual(state1.toolCallIndex.get("call_mcp_1"), { blockIdx: 1, itemIdx: 0 });

  const events2 = [
    ...events1,
    {
      seq: 3,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:02Z",
      payload: {
        run_id: "run_a",
        parent_session_id: "s1",
        parent_call_id: "call_mcp_1",
        kind: "native",
        engine: "codex",
        revision: 1,
        status: "running",
        title: "Worker A",
      },
    },
    {
      seq: 4,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:03Z",
      payload: {
        run_id: "run_b",
        parent_session_id: "s1",
        parent_call_id: "call_mcp_1",
        kind: "native",
        engine: "claude",
        revision: 1,
        status: "starting",
        title: "Worker B",
      },
    },
  ];
  const state2 = buildTimelineIncremental(state1, events2);
  assert.equal(state2.blocks.length, 2);
  assert.strictEqual(state2.blocks[0], state1.blocks[0]);
  // Tools block and items array must be shallow-cloned for React.memo
  assert.notStrictEqual(state2.blocks[1], state1.blocks[1]);
  assert.notStrictEqual(state2.blocks[1].items, state1.blocks[1].items);
  assert.equal(state2.blocks[1].items[0].subagents?.length, 2);
  assert.equal(state2.blocks[1].items[0].subagents?.[0].run_id, "run_a");
  assert.equal(state2.blocks[1].items[0].subagents?.[1].run_id, "run_b");
  assert.deepEqual(state2.subagentIndex.get("run_a"), {
    blockIdx: 1,
    attachedToolCallID: "call_mcp_1",
  });

  // Updating attached run_a immutably clones tools block & items again
  const events3 = [
    ...events2,
    {
      seq: 5,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:05Z",
      payload: {
        run_id: "run_a",
        parent_session_id: "s1",
        parent_call_id: "call_mcp_1",
        kind: "native",
        engine: "codex",
        revision: 2,
        status: "completed",
        summary: "Done A",
      },
    },
  ];
  const state3 = buildTimelineIncremental(state2, events3);
  assert.notStrictEqual(state3.blocks[1], state2.blocks[1]);
  assert.notStrictEqual(state3.blocks[1].items, state2.blocks[1].items);
  assert.equal(state3.blocks[1].items[0].subagents?.[0].status, "completed");
  assert.equal(state3.blocks[1].items[0].subagents?.[1].status, "starting");
});

test("subagent.lifecycle arriving before tool_call migrates cleanly when matching tool_call arrives", () => {
  const events1 = [
    {
      seq: 1,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:01Z",
      payload: {
        run_id: "run_early_1",
        parent_session_id: "s1",
        parent_call_id: "call_late",
        kind: "native",
        engine: "codex",
        revision: 1,
        status: "running",
        title: "Early 1",
      },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:02Z",
      payload: {
        run_id: "run_early_2",
        parent_session_id: "s1",
        parent_call_id: "call_late",
        kind: "native",
        engine: "pi",
        revision: 1,
        status: "running",
        title: "Early 2",
      },
    },
  ];

  const state1 = buildTimelineIncremental(null, events1);
  assert.equal(state1.blocks.length, 2);
  assert.equal(state1.blocks[0].kind, "subagent");
  assert.equal(state1.blocks[1].kind, "subagent");

  const events2 = [
    ...events1,
    {
      seq: 3,
      session_id: "s1",
      type: "worker.tool_call",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:03Z",
      payload: {
        call_id: "call_late",
        tool: "invoke_subagent",
        summary: "spawn",
      },
    },
  ];

  const state2 = buildTimelineIncremental(state1, events2);
  assert.equal(state2.blocks.length, 1);
  assert.equal(state2.blocks[0].kind, "tools");
  assert.equal(state2.blocks[0].items[0].subagents?.length, 2);
  assert.equal(state2.blocks[0].items[0].subagents?.[0].run_id, "run_early_1");
  assert.equal(state2.blocks[0].items[0].subagents?.[1].run_id, "run_early_2");
  assert.deepEqual(state2.subagentIndex.get("run_early_1"), {
    blockIdx: 0,
    attachedToolCallID: "call_late",
  });
  assert.deepEqual(state2.toolCallIndex.get("call_late"), {
    blockIdx: 0,
    itemIdx: 0,
  });
});

test("unmatched parent_call_id stays standalone (no heuristic match) and re-attaches when older history is prepended", () => {
  const tailOnly = [
    {
      seq: 10,
      session_id: "s1",
      type: "worker.tool_call",
      worker: "gemini",
      timestamp: "2026-12-20T09:05:00Z",
      payload: {
        call_id: "call_other",
        tool: "axon_invoke_agent",
        summary: "Same task text",
      },
    },
    {
      seq: 11,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:05:00Z",
      payload: {
        run_id: "run_orphan",
        parent_session_id: "s1",
        parent_call_id: "call_from_earlier_page",
        kind: "managed_session",
        engine: "codex",
        revision: 1,
        status: "completed",
        title: "Same task text",
      },
    },
  ];

  const state1 = buildTimelineIncremental(null, tailOnly);
  // Must NOT heuristically attach to call_other
  assert.equal(state1.blocks.length, 2);
  assert.equal(state1.blocks[0].kind, "tools");
  assert.equal(state1.blocks[0].items[0].subagents, undefined);
  assert.equal(state1.blocks[1].kind, "subagent");

  // Prepending older history containing call_from_earlier_page rebuilds & attaches accurately
  const withOlder = [
    {
      seq: 2,
      session_id: "s1",
      type: "worker.tool_call",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:00Z",
      payload: {
        call_id: "call_from_earlier_page",
        tool: "axon_invoke_agent",
        summary: "Earlier call",
      },
    },
    ...tailOnly,
  ];
  const state2 = buildTimelineIncremental(state1, withOlder);
  assert.equal(state2.blocks.length, 1);
  assert.equal(state2.blocks[0].kind, "tools");
  assert.equal(state2.blocks[0].items[0].call_id, "call_from_earlier_page");
  assert.equal(state2.blocks[0].items[0].subagents?.[0].run_id, "run_orphan");
  assert.equal(state2.blocks[0].items[1].subagents, undefined);
});

test("buildTimeline deduplicates legacy delegation system.notice when matching subagent.lifecycle exists and ignores subagent.event", () => {
  const blocks = buildTimeline([
    {
      seq: 1,
      session_id: "s1",
      type: "system.notice",
      source_surface: "delegation",
      timestamp: "2026-12-20T09:00:01Z",
      payload: {
        message: "已派发子会话",
        delegation_id: "dlg_100",
        child_session_id: "child_100",
        status: "running",
      },
    },
    {
      seq: 2,
      session_id: "s1",
      type: "subagent.event",
      worker: "codex",
      timestamp: "2026-12-20T09:00:02Z",
      payload: {
        run_id: "run_100",
        inner_type: "worker.delta",
        payload: { delta: "must not leak to parent timeline" },
      },
    },
    {
      seq: 3,
      session_id: "s1",
      type: "subagent.lifecycle",
      worker: "gemini",
      timestamp: "2026-12-20T09:00:03Z",
      payload: {
        run_id: "run_100",
        parent_session_id: "s1",
        kind: "managed_session",
        engine: "codex",
        delegation_id: "dlg_100",
        child_session_id: "child_100",
        revision: 1,
        status: "running",
        title: "Managed run",
      },
    },
    {
      seq: 4,
      session_id: "s1",
      type: "system.notice",
      source_surface: "delegation",
      timestamp: "2026-12-20T09:00:10Z",
      payload: {
        message: "已完成子会话",
        delegation_id: "dlg_100",
        child_session_id: "child_100",
        status: "completed",
      },
    },
    {
      seq: 5,
      session_id: "s1",
      type: "system.notice",
      source_surface: "delegation",
      timestamp: "2026-12-20T09:00:11Z",
      payload: {
        message: "旧委派无 lifecycle",
        delegation_id: "dlg_legacy_only",
        child_session_id: "child_legacy",
        status: "completed",
      },
    },
  ]);

  assert.equal(blocks.length, 2);
  assert.equal(blocks[0].kind, "subagent");
  assert.equal(blocks[0].run.run_id, "run_100");
  assert.equal(blocks[1].kind, "notice");
  assert.equal(blocks[1].childSessionId, "child_legacy");
});
