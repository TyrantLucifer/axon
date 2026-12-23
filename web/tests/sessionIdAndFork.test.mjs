import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import test from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

const executablePath = process.env.CHROME_BIN || [
  chromium.executablePath(), "/usr/bin/chromium", "/usr/bin/google-chrome",
].find(existsSync);

test("workspace shows copyable session id and supports full and turn-level conversation fork", {
  skip: !executablePath && "Set CHROME_BIN to run the workspace browser test",
}, async (t) => {
  const server = await createServer({
    configFile: false,
    server: { host: "127.0.0.1", port: 0, hmr: false },
  });
  t.after(() => server.close());
  await server.listen();

  const browser = await chromium.launch({ executablePath });
  t.after(() => browser.close());
  const page = await browser.newPage({ serviceWorkers: "block" });
  page.setDefaultTimeout(10000);

  const sessions = [
    {
      id: "sess_demo_123",
      title: "会话 ID 与分叉测试",
      category: "coding",
      status: "idle",
      zone: "default",
      branch: "axon/sess_demo_123",
      active_worker: { adapter_name: "codex" },
      pinned: false,
      created_at: "2026-12-20T00:00:00Z",
      updated_at: "2026-12-20T00:00:00Z",
    },
  ];
  const eventsBySession = {
    sess_demo_123: [
      {
        seq: 1,
        session_id: "sess_demo_123",
        type: "user.message",
        source_surface: "web",
        worker: "codex",
        timestamp: "2026-12-20T00:00:01Z",
        payload: { text: "第一轮问题" },
      },
      {
        seq: 2,
        session_id: "sess_demo_123",
        type: "worker.delta",
        worker: "codex",
        timestamp: "2026-12-20T00:00:02Z",
        payload: { delta: "第一轮回复" },
      },
    ],
  };
  const forkPayloads = [];
  let forkSeqCounter = 0;

  await page.route("**/api/v1/**", (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;

    const forkMatch = path.match(/^\/api\/v1\/sessions\/([^/]+)\/fork$/);
    if (forkMatch && request.method() === "POST") {
      const sourceId = decodeURIComponent(forkMatch[1]);
      const body = request.postDataJSON() ?? {};
      forkPayloads.push({ sourceId, body });
      forkSeqCounter += 1;
      const forkedId = `sess_fork_${forkSeqCounter}`;
      const forked = {
        id: forkedId,
        title: body.title || `会话 ID 与分叉测试 (Fork)`,
        category: "coding",
        status: "idle",
        zone: "default",
        forked_from_session_id: sourceId,
        forked_at_seq: body.up_to_seq || 2,
        active_worker: { adapter_name: "codex" },
        pinned: false,
        created_at: "2026-12-20T00:01:00Z",
        updated_at: "2026-12-20T00:01:00Z",
      };
      sessions.unshift(forked);
      eventsBySession[forkedId] = (eventsBySession[sourceId] || []).filter(
        (ev) => !body.up_to_seq || ev.seq <= body.up_to_seq
      );
      return route.fulfill({ status: 201, json: forked });
    }

    const evMatch = path.match(/^\/api\/v1\/sessions\/([^/]+)\/events$/);
    if (evMatch) {
      const sid = decodeURIComponent(evMatch[1]);
      return route.fulfill({ json: { events: eventsBySession[sid] ?? [] } });
    }

    const usageMatch = path.match(/^\/api\/v1\/sessions\/([^/]+)\/usage$/);
    if (usageMatch) {
      return route.fulfill({ json: { total: { total_tokens: 0 } } });
    }

    const data = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
      "/api/v1/sessions": { sessions },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });

  await page.goto(server.resolvedUrls.local[0]);

  // 1. Session ID pill is visibly displayed in stage header.
  const idPill = page.locator(".ax-stage-id-pill");
  await idPill.waitFor();
  assert.equal((await idPill.innerText()).trim(), "sess_demo_123");

  // 2. Turn-level fork from the agent reply sends up_to_seq = 2 and switches to sess_fork_1.
  await page.locator(".agent-footer-actions button[title='从这条回复处分叉出新对话']").click();
  await idPill.getByText("sess_fork_1").waitFor();
  assert.equal(forkPayloads.length, 1);
  assert.equal(forkPayloads[0].sourceId, "sess_demo_123");
  assert.equal(forkPayloads[0].body.up_to_seq, 2);

  // Forked session shows back-link to original session.
  const originBtn = page.locator(".ax-stage-header button", { hasText: "原会话" });
  await originBtn.waitFor();

  // 3. Header quick fork button forks full conversation from sess_fork_1 -> sess_fork_2.
  await page.locator(".ax-stage-header button[aria-label='分叉当前对话']").click();
  await idPill.getByText("sess_fork_2").waitFor();
  assert.equal(forkPayloads.length, 2);
  assert.equal(forkPayloads[1].sourceId, "sess_fork_1");
  assert.equal(forkPayloads[1].body.up_to_seq, undefined);
});
