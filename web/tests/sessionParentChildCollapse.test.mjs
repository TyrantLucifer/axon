import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import test from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

const executablePath = process.env.CHROME_BIN || [
  chromium.executablePath(),
  "/usr/bin/chromium",
  "/usr/bin/google-chrome",
].find(existsSync);

test("session sidebar separates parent and child sessions and folds children by default", {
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
      id: "sess_super",
      is_super: true,
      title: "中枢主脑 · Axon Core",
      status: "idle",
      active_worker: { adapter_name: "codex" },
      updated_at: "2026-12-25T10:10:00Z",
    },
    {
      id: "child_super_1",
      parent_session_id: "sess_super",
      title: "中枢委派告警排查 A",
      category: "delegation",
      status: "running",
      active_worker: { adapter_name: "agy" },
      updated_at: "2026-12-25T10:09:00Z",
    },
    {
      id: "child_super_2",
      parent_session_id: "sess_super",
      title: "中枢委派日报总结 B",
      category: "delegation",
      status: "idle",
      active_worker: { adapter_name: "pi" },
      updated_at: "2026-12-25T10:08:00Z",
    },
    {
      id: "parent_1",
      title: "父会话：优化对话列表",
      category: "coding",
      status: "idle",
      active_worker: { adapter_name: "agy" },
      updated_at: "2026-12-25T10:07:00Z",
    },
    {
      id: "child_p1_1",
      parent_session_id: "parent_1",
      title: "子会话：审查侧边栏 Diff",
      category: "delegation",
      status: "idle",
      active_worker: { adapter_name: "codex" },
      updated_at: "2026-12-25T10:06:00Z",
    },
    {
      id: "child_p1_2",
      parent_session_id: "parent_1",
      title: "子会话：检查虚拟滚动",
      category: "代码评审",
      status: "idle",
      active_worker: { adapter_name: "claude" },
      updated_at: "2026-12-25T10:05:00Z",
    },
    {
      id: "parent_2",
      title: "父会话：无子任务对话",
      category: "coding",
      status: "idle",
      active_worker: { adapter_name: "pi" },
      updated_at: "2026-12-25T10:04:00Z",
    },
    {
      id: "child_orphan_1",
      parent_session_id: "deleted_parent_999",
      title: "孤儿子会话：历史归档父任务",
      category: "delegation",
      status: "idle",
      active_worker: { adapter_name: "codex" },
      updated_at: "2026-12-25T10:03:00Z",
    },
  ];

  await page.route("**/api/v1/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/api/v1/sessions") {
      return route.fulfill({ json: { sessions } });
    }
    if (path === "/api/v1/super/overview") {
      return route.fulfill({ json: { session: sessions[0], pending_decisions: [], active_delegations: [] } });
    }
    if (path.endsWith("/events")) {
      return route.fulfill({ json: { events: [] } });
    }
    if (path.endsWith("/usage")) {
      return route.fulfill({ json: { total: { total_tokens: 0 } } });
    }
    const data = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });

  await page.goto(server.resolvedUrls.local[0]);

  const sidebar = page.locator("aside.ax-session-sidebar");
  // Top-level parents appear immediately; child sessions are folded by default.
  await sidebar.locator(".ax-session-item", { hasText: "父会话：优化对话列表" }).waitFor();
  await sidebar.locator(".ax-session-item", { hasText: "父会话：无子任务对话" }).waitFor();
  assert.equal(await sidebar.locator(".ax-session-item", { hasText: "子会话：审查侧边栏 Diff" }).count(), 0);
  assert.equal(await sidebar.locator(".ax-session-item", { hasText: "子会话：检查虚拟滚动" }).count(), 0);
  assert.equal(await sidebar.locator(".ax-session-item", { hasText: "中枢委派告警排查 A" }).count(), 0);

  // Cold start prefers a top-level parent session over a more recent child session.
  await page.locator(".ax-stage-id-pill", { hasText: "parent_1" }).waitFor();

  // Parent toggle unfolds both children (including non-delegation category child) inline.
  const parentToggle = sidebar.locator(".ax-session-children-toggle", { hasText: "2 个子会话" });
  await parentToggle.waitFor();
  await parentToggle.click();

  await sidebar.locator(".ax-session-item.is-child", { hasText: "子会话：审查侧边栏 Diff" }).waitFor();
  await sidebar.locator(".ax-session-item.is-child", { hasText: "子会话：检查虚拟滚动" }).waitFor();

  // Super card shows collapsible children bar with live running count.
  const superToggle = sidebar.locator(".ax-super-children-bar");
  await superToggle.waitFor();
  assert.match(await superToggle.innerText(), /2 个子会话/);
  assert.match(await superToggle.innerText(), /1 运行中/);
  await superToggle.click();

  await sidebar.locator(".ax-session-section-row", { hasText: "中枢主脑子会话" }).waitFor();
  await sidebar.locator(".ax-session-item.is-child", { hasText: "中枢委派告警排查 A" }).waitFor();
  await sidebar.locator(".ax-session-section-row", { hasText: "主会话" }).waitFor();

  // One-click collapse button folds both super and parent child groups back.
  await sidebar.locator(".ax-hygiene-toggle", { hasText: "折叠子会话" }).click();
  assert.equal(await sidebar.locator(".ax-session-item.is-child").count(), 0);

  // Search auto-expands matching child sessions without requiring manual clicks.
  await sidebar.getByLabel("搜索对话、标签或仓库").fill("虚拟滚动");
  await sidebar.locator(".ax-session-item.is-child", { hasText: "子会话：检查虚拟滚动" }).waitFor();
  await sidebar.getByLabel("搜索对话、标签或仓库").fill("");

  // Selecting an orphan child in flat 委派 tab and switching back to 全部 auto-expands 其他子会话.
  await sidebar.getByRole("tab", { name: /委派/ }).click();
  await sidebar.locator(".ax-session-item", { hasText: "孤儿子会话：历史归档父任务" }).click();
  await sidebar.getByRole("tab", { name: /全部/ }).click();
  await sidebar.locator(".ax-session-item.is-child.is-active", { hasText: "孤儿子会话：历史归档父任务" }).waitFor();
});
