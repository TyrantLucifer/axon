import test from "node:test";
import assert from "node:assert/strict";

import {
  buildTimeline,
  buildTimelineIncremental,
  formatAskQuestionReply,
  isAskQuestionTool,
  parseAskQuestions,
  stripDuplicateAskQuestionText,
} from "../src/utils/timeline.ts";

test("parseAskQuestions parses Antigravity ask_question and Claude AskUserQuestion schemas", () => {
  assert.equal(isAskQuestionTool("ask_question"), true);
  assert.equal(isAskQuestionTool("AskUserQuestion"), true);
  assert.equal(isAskQuestionTool("request_user_input"), true);
  assert.equal(isAskQuestionTool("run_command"), false);

  const agyQuestions = parseAskQuestions({
    questions: [
      {
        is_multi_select: false,
        question: "仓库可见性怎么定？",
        options: [
          "(Recommended) 单仓全公开（public）",
          "拆仓方案：课件放 public，答案放 private",
        ],
      },
      {
        is_multi_select: true,
        question: "后续语言支持选哪些？",
        options: ["Go", "Python（推荐）"],
      },
    ],
  });
  assert.equal(agyQuestions.length, 2);
  assert.equal(agyQuestions[0].multiSelect, false);
  assert.equal(agyQuestions[0].options[0].recommended, true);
  assert.equal(agyQuestions[0].options[0].label, "单仓全公开（public）");
  assert.equal(
    agyQuestions[0].options[0].rawLabel,
    "(Recommended) 单仓全公开（public）"
  );
  assert.equal(agyQuestions[0].options[1].recommended, undefined);
  assert.equal(agyQuestions[1].multiSelect, true);
  assert.equal(agyQuestions[1].options[1].recommended, true);
  assert.equal(agyQuestions[1].options[1].label, "Python");

  const claudeQuestions = parseAskQuestions({
    questions: [
      {
        header: "Auth",
        question: "Which auth method should we implement?",
        multiSelect: false,
        options: [
          { label: "OAuth 2.0", description: "Recommended for external SSO", recommended: true },
          { label: "API Token", description: "Simple static secret" },
        ],
      },
    ],
  });
  assert.equal(claudeQuestions.length, 1);
  assert.equal(claudeQuestions[0].header, "Auth");
  assert.equal(claudeQuestions[0].options[0].label, "OAuth 2.0");
  assert.equal(claudeQuestions[0].options[0].description, "Recommended for external SSO");
  assert.equal(claudeQuestions[0].options[0].recommended, true);
});

test("stripDuplicateAskQuestionText removes exact ACP fallback dump while preserving real prose", () => {
  const qs = parseAskQuestions({
    questions: [
      {
        is_multi_select: false,
        question: "仓库可见性怎么定？（Free 组织下开 GitHub Pages 必须为 public）",
        options: [
          "(Recommended) 单仓全公开（public）：课件 + Java 脚手架 + 验收用例全放一起",
          "拆仓方案：课件放 public，答案放 private",
        ],
      },
      {
        is_multi_select: false,
        question: "仓库名定哪个？",
        options: ["(Recommended) backend-ai-coding", "ai-coding-interview"],
      },
    ],
  });

  const exactFallback = [
    "",
    "仓库可见性怎么定？（Free 组织下开 GitHub Pages 必须为 public）",
    "- [1] (Recommended) 单仓全公开（public）：课件 + Java 脚手架 + 验收用例全放一起",
    "- [2] 拆仓方案：课件放 public，答案放 private",
    "",
    "仓库名定哪个？",
    "- [1] (Recommended) backend-ai-coding",
    "- [2] ai-coding-interview",
    "",
  ].join("\n");
  assert.equal(stripDuplicateAskQuestionText(exactFallback, qs), "");

  const withExtraProse = exactFallback + "\n确认后我立刻建仓并生成脚手架。";
  assert.equal(
    stripDuplicateAskQuestionText(withExtraProse, qs),
    "确认后我立刻建仓并生成脚手架。"
  );

  const unrelatedProse = "我已经检查了仓库环境，随时可以继续。";
  assert.equal(stripDuplicateAskQuestionText(unrelatedProse, qs), unrelatedProse);
});

test("formatAskQuestionReply formats single, multi-select, multi-question, and custom Other replies", () => {
  const singleQ = parseAskQuestions({
    questions: [
      {
        question: "是否启用 GitHub Pages？",
        options: ["(Recommended) 启用", "暂不启用"],
        is_multi_select: false,
      },
    ],
  });
  assert.equal(
    formatAskQuestionReply(singleQ, [
      { selectedIndices: [0], useOther: false, otherText: "" },
    ]),
    "[1] 启用"
  );
  assert.equal(
    formatAskQuestionReply(singleQ, [
      { selectedIndices: [], useOther: true, otherText: "先本地预览再决定" },
    ]),
    "先本地预览再决定"
  );

  const multiQs = parseAskQuestions({
    questions: [
      {
        question: "仓库名定哪个？",
        options: ["(Recommended) backend-ai-coding", "ai-coding-interview"],
        is_multi_select: false,
      },
      {
        question: "后续语言支持？",
        options: ["Go", "Python"],
        is_multi_select: true,
      },
    ],
  });
  const reply = formatAskQuestionReply(multiQs, [
    { selectedIndices: [0], useOther: false, otherText: "" },
    { selectedIndices: [0, 1], useOther: true, otherText: "Rust" },
  ]);
  assert.equal(
    reply,
    "1. 仓库名定哪个？ → [1] backend-ai-coding\n2. 后续语言支持？ → [1] Go；[2] Python；其他：Rust"
  );
});

test("buildTimeline & buildTimelineIncremental adapt ask_question, suppress duplicate delta, ignore delegation notices, and resolve on user reply", () => {
  const baseEvents = [
    {
      seq: 1,
      session_id: "sess_q",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-27T14:35:00Z",
      payload: { text: "帮我建一个教学仓库" },
    },
    {
      seq: 2,
      session_id: "sess_q",
      type: "worker.delta",
      worker: "agy",
      timestamp: "2026-12-27T14:36:35Z",
      payload: { delta: "建仓前确认 2 个细节：" },
    },
    {
      seq: 3,
      session_id: "sess_q",
      type: "worker.tool_call",
      worker: "agy",
      timestamp: "2026-12-27T14:36:40Z",
      payload: {
        call_id: "call_ask_1",
        tool: "ask_question",
        category: "question",
        title: "向用户确认",
        args: {
          questions: [
            {
              question: "仓库可见性？",
              options: ["(Recommended) public", "private"],
              is_multi_select: false,
            },
            {
              question: "仓库名？",
              options: ["(Recommended) backend-ai-coding", "ydata-ai-coding"],
              is_multi_select: false,
            },
          ],
        },
      },
    },
    {
      seq: 4,
      session_id: "sess_q",
      type: "worker.delta",
      worker: "agy",
      timestamp: "2026-12-27T14:36:40Z",
      payload: {
        delta:
          "\n仓库可见性？\n- [1] (Recommended) public\n- [2] private\n\n仓库名？\n- [1] (Recommended) backend-ai-coding\n- [2] ydata-ai-coding\n",
      },
    },
    {
      seq: 5,
      session_id: "sess_q",
      type: "system.notice",
      source_surface: "delegation",
      timestamp: "2026-12-27T14:38:33Z",
      payload: {
        message: "已委派后台专家 RSI",
        delegation_id: "dlg_1",
        child_session_id: "sess_child_1",
      },
    },
  ];

  const blocks = buildTimeline(baseEvents);
  // Expect: user, agent preamble, question card, delegation notice (NO duplicate tool group, NO duplicate fallback agent text!)
  assert.deepEqual(
    blocks.map((b) => b.kind),
    ["user", "agent", "question", "notice"]
  );
  const qBlock = blocks[2];
  assert.equal(qBlock.kind, "question");
  assert.equal(qBlock.questions.length, 2);
  assert.equal(qBlock.answered, false);

  // Incremental append of real user reply resolves the question card immutably.
  const state1 = buildTimelineIncremental(null, baseEvents);
  const withReply = [
    ...baseEvents,
    {
      seq: 6,
      session_id: "sess_q",
      type: "user.message",
      source_surface: "web",
      timestamp: "2026-12-27T14:40:00Z",
      payload: {
        text: "1. 仓库可见性？ → [1] public\n2. 仓库名？ → [1] backend-ai-coding",
      },
    },
  ];
  const state2 = buildTimelineIncremental(state1, withReply);
  assert.equal(state2.blocks.length, 5);
  assert.equal(state2.blocks[2].kind, "question");
  assert.equal(state2.blocks[2].answered, true);
  assert.match(state2.blocks[2].answerText || "", /backend-ai-coding/);
  // Historical preamble block keeps identity; resolved question block gets a new object identity.
  assert.equal(state2.blocks[1], state1.blocks[1]);
  assert.notEqual(state2.blocks[2], state1.blocks[2]);
});

test("chunked ask_question fallback delta deduplicates completely and prose with matching list items is never stripped", () => {
  const toolCallEv = {
    seq: 1,
    session_id: "sess_chunk",
    type: "worker.tool_call",
    worker: "agy",
    timestamp: "2026-12-27T14:40:00Z",
    payload: {
      call_id: "call_lang",
      tool: "ask_question",
      args: {
        questions: [
          {
            question: "语言？",
            options: ["Go", "Java"],
            is_multi_select: false,
          },
        ],
      },
    },
  };

  // Chunked fallback output: chunk 1 has Q + opt1, chunk 2 has opt2 -> must leave zero residual agent block.
  const s1 = buildTimelineIncremental(null, [
    toolCallEv,
    {
      seq: 2,
      session_id: "sess_chunk",
      type: "worker.delta",
      worker: "agy",
      timestamp: "2026-12-27T14:40:01Z",
      payload: { delta: "语言？\n- [1] Go\n" },
    },
  ]);
  const s2 = buildTimelineIncremental(s1, [
    ...s1.sourceEvents,
    {
      seq: 3,
      session_id: "sess_chunk",
      type: "worker.delta",
      worker: "agy",
      timestamp: "2026-12-27T14:40:02Z",
      payload: { delta: "- [2] Java\n" },
    },
  ]);
  assert.deepEqual(
    s2.blocks.map((b) => b.kind),
    ["question"]
  );

  // Prose containing the question heading and a bullet with the same name as an option must stay 100% intact.
  const prose = "语言？\n现有服务使用\n- Go\n- Rust";
  const blocksProse = buildTimeline([
    toolCallEv,
    {
      seq: 2,
      session_id: "sess_chunk",
      type: "worker.delta",
      worker: "agy",
      timestamp: "2026-12-27T14:40:01Z",
      payload: { delta: prose },
    },
  ]);
  assert.deepEqual(
    blocksProse.map((b) => b.kind),
    ["question", "agent"]
  );
  assert.equal(blocksProse[1].markdown, prose);
});

test("non-terminal or error tool_result never falsely resolves ask_question card", () => {
  const events = [
    {
      seq: 1,
      session_id: "sess_res",
      type: "worker.tool_call",
      worker: "claude",
      timestamp: "2026-12-27T14:40:00Z",
      payload: {
        call_id: "call_err_1",
        tool: "AskUserQuestion",
        args: {
          questions: [
            {
              question: "Deploy target?",
              options: [{ label: "Staging" }, { label: "Prod" }],
              multiSelect: false,
            },
          ],
        },
      },
    },
    {
      seq: 2,
      session_id: "sess_res",
      type: "worker.tool_result",
      worker: "claude",
      timestamp: "2026-12-27T14:40:01Z",
      payload: {
        call_id: "call_err_1",
        tool: "AskUserQuestion",
        status: "running",
        is_partial: true,
        output: "waiting...",
      },
    },
    {
      seq: 3,
      session_id: "sess_res",
      type: "worker.tool_result",
      worker: "claude",
      timestamp: "2026-12-27T14:40:02Z",
      payload: {
        call_id: "call_err_1",
        tool: "AskUserQuestion",
        status: "error",
        output: "headless mode denied interactive prompt",
      },
    },
  ];
  const blocks = buildTimeline(events);
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0].kind, "question");
  assert.equal(blocks[0].answered, false);

  // Terminal success result DOES resolve the card.
  const resolved = buildTimeline([
    events[0],
    {
      seq: 4,
      session_id: "sess_res",
      type: "worker.tool_result",
      worker: "claude",
      timestamp: "2026-12-27T14:40:05Z",
      payload: {
        call_id: "call_err_1",
        tool: "AskUserQuestion",
        status: "success",
        output: "[1] Staging",
      },
    },
  ]);
  assert.equal(resolved[0].kind, "question");
  assert.equal(resolved[0].answered, true);
  assert.equal(resolved[0].answerText, "[1] Staging");
});
