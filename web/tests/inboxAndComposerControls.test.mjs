import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import test from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

const executablePath = process.env.CHROME_BIN || [
  chromium.executablePath(), "/usr/bin/chromium", "/usr/bin/google-chrome",
].find(existsSync);

test("composer restores model/thinking/send-mode controls & compact context ring, and inbox supports multi-select and ignore-all", {
  skip: !executablePath && "Set CHROME_BIN to run the browser test",
}, async (t) => {
  const server = await createServer({
    configFile: false,
    server: { host: "127.0.0.1", port: 0, hmr: false },
  });
  t.after(() => server.close());
  await server.listen();

  const browser = await chromium.launch({ executablePath });
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1280, height: 800 },
    serviceWorkers: "block",
  });
  page.setDefaultTimeout(10000);

  let session = {
    id: "sess_ctrl_1",
    title: "Composer & Inbox 控制测试",
    category: "coding",
    status: "idle",
    zone: "default",
    active_worker: { adapter_name: "codex", model: "gpt-5.4", thinking_level: "medium" },
    pinned: false,
    created_at: "2026-12-20T00:00:00Z",
    updated_at: "2026-12-20T00:00:00Z",
  };
  let inboxItems = [
    {
      id: "inb_1",
      signal_id: "sig_1",
      zone: "corp",
      level: "P1",
      title: "告警一：构建失败",
      summary: "CI 流水线构建超时",
      raw_content: "CI 流水线构建超时",
      created_at: "2026-12-20T00:00:01Z",
    },
    {
      id: "inb_2",
      signal_id: "sig_2",
      zone: "corp",
      level: "P2",
      title: "消息二：发布提醒",
      summary: "今晚 20:00 发布窗口",
      raw_content: "今晚 20:00 发布窗口",
      created_at: "2026-12-20T00:00:02Z",
    },
    {
      id: "inb_3",
      signal_id: "sig_3",
      zone: "corp",
      level: "P2",
      title: "消息三：日常巡检",
      summary: "节点磁盘正常",
      raw_content: "节点磁盘正常",
      created_at: "2026-12-20T00:00:03Z",
    },
  ];

  const configPatches = [];
  const promptTexts = [];
  const dismissBatches = [];

  await page.route("**/api/v1/**", (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;

    if (path === "/api/v1/sessions/sess_ctrl_1/config" && request.method() === "PATCH") {
      const body = request.postDataJSON() ?? {};
      configPatches.push(body);
      session = {
        ...session,
        active_worker: {
          ...session.active_worker,
          model: body.model ?? "",
          thinking_level: body.thinking_level ?? "",
        },
      };
      return route.fulfill({ json: session });
    }

    if (path === "/api/v1/sessions/sess_ctrl_1/prompt" && request.method() === "POST") {
      const body = request.postDataJSON() ?? {};
      promptTexts.push(body.text || "");
      return route.fulfill({ status: 202, json: { status: "accepted" } });
    }

    if (path === "/api/v1/sessions/sess_ctrl_1/usage") {
      return route.fulfill({
        json: {
          session_id: "sess_ctrl_1",
          adapter: "codex",
          model: session.active_worker.model,
          context_tokens: 64000,
          context_window: 200000,
          context_percent: 32,
          cache_hit_rate: 55.5,
          turns: 4,
          total: {
            total_tokens: 120000,
            uncached_input: 50000,
            cache_read: 60000,
            cache_write: 0,
            output: 10000,
            reasoning: 2500,
            cost_usd: 0.42,
          },
        },
      });
    }

    if (path === "/api/v1/sessions/sess_ctrl_1/events") {
      return route.fulfill({ json: { events: [] } });
    }

    if (path === "/api/v1/inbox" && request.method() === "GET") {
      return route.fulfill({ json: { items: inboxItems } });
    }

    if (path === "/api/v1/inbox/dismiss-batch" && request.method() === "POST") {
      const body = request.postDataJSON() ?? {};
      dismissBatches.push(body);
      let dismissed = 0;
      if (body.all) {
        dismissed = inboxItems.length;
        inboxItems = [];
      } else if (Array.isArray(body.ids)) {
        const drop = new Set(body.ids);
        const before = inboxItems.length;
        inboxItems = inboxItems.filter((it) => !drop.has(it.id));
        dismissed = before - inboxItems.length;
      }
      return route.fulfill({ json: { status: "dismissed", dismissed } });
    }

    const data = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
      "/api/v1/sessions": { sessions: [session] },
      "/api/v1/workers": {
        workers: [
          {
            name: "codex",
            is_default: true,
            default_model: "gpt-5.4",
            default_thinking: "medium",
            thinking_levels: ["low", "medium", "high"],
            models: [
              { id: "gpt-5.4", label: "GPT-5.4", thinking_levels: ["low", "medium", "high"] },
              { id: "gpt-5.4-mini", label: "GPT-5.4 Mini", thinking_levels: ["low", "medium"] },
            ],
          },
        ],
      },
      "/api/v1/super/overview": { pending_decisions: [] },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });

  await page.goto(server.resolvedUrls.local[0]);

  // 1. Composer model & thinking effort switchers exist and update backend config.
  const modelBtn = page.locator(".ax-composer-footer button[aria-label='切换模型']");
  await modelBtn.waitFor();
  await modelBtn.click();
  await page.locator(".select-menu-popover button", { hasText: "GPT-5.4 Mini" }).click();
  assert.equal(configPatches.length, 1);
  assert.equal(configPatches[0].model, "gpt-5.4-mini");

  const thinkingBtn = page.locator(".ax-composer-footer button[aria-label='切换思考强度']");
  await thinkingBtn.waitFor();
  await thinkingBtn.click();
  await page.locator(".select-menu-popover button", { hasText: "低 (low)" }).click();
  assert.equal(configPatches.length, 2);
  assert.equal(configPatches[1].thinking_level, "low");

  // 2. Composer send mode toggle switches Enter vs Cmd/Ctrl+Enter.
  const sendModeBtn = page.locator(".ax-composer-footer button[aria-label='切换发送快捷键模式']");
  await sendModeBtn.waitFor();
  assert.match(await sendModeBtn.innerText(), /Enter/);
  await sendModeBtn.click();
  assert.match(await sendModeBtn.innerText(), /⌘\+Enter/);

  const composer = page.locator("textarea.composer-input");
  await composer.fill("第一行");
  await composer.press("Enter");
  assert.equal(promptTexts.length, 0, "plain Enter should insert newline in mod_enter mode");
  await composer.press("Control+Enter");
  await page.waitForTimeout(150);
  assert.equal(promptTexts.length, 1);
  assert.equal(promptTexts[0], "第一行");

  // 3. Compact context progress ring in composer opens viewport-safe popover with details.
  const ringBtn = page.locator(".ax-composer-footer-right .usage-pill-trigger.is-compact");
  await ringBtn.waitFor();
  await ringBtn.click();
  const popover = page.locator(".usage-popover.is-portal");
  await popover.waitFor();
  assert.match(await popover.innerText(), /64\.0K \/ 200\.0K \(32\.0%\)/);
  const popBox = await popover.boundingBox();
  assert.ok(popBox && popBox.y >= 0 && popBox.y + popBox.height <= 800, "usage popover must stay within viewport");
  await page.keyboard.press("Escape");

  // 4. Inbox multi-select ignore & one-click ignore all.
  await page.goto(`${server.resolvedUrls.local[0]}inbox`);
  await page.locator(".ax-inbox-card").first().waitFor();
  assert.equal(await page.locator(".ax-inbox-card").count(), 3);

  await page.locator("button[aria-label='选择消息：告警一：构建失败']").click();
  await page.locator("button[aria-label='选择消息：消息二：发布提醒']").click();
  await page.locator("button", { hasText: "忽略选中 (2)" }).click();
  await page.waitForFunction(() => document.querySelectorAll(".ax-inbox-card").length === 1);
  assert.equal(dismissBatches.length, 1);
  assert.deepEqual(dismissBatches[0].ids, ["inb_1", "inb_2"]);

  // One-click ignore all remaining items with inline confirmation on the "全部" tab.
  await page.locator(".ax-segmented-btn", { hasText: /^全部/ }).click();
  await page.locator("button", { hasText: "一键忽略" }).click();
  await page.locator("button", { hasText: "确认一键忽略全部" }).click();
  await page.waitForFunction(() => document.querySelectorAll(".ax-inbox-card").length === 0);
  assert.equal(dismissBatches.length, 2);
  assert.equal(dismissBatches[1].all, true);
});
