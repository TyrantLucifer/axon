import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import test from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import {
  DEFAULT_AUTODISPATCH_CONFIG,
  FEISHU_COMMAND_EXAMPLES,
  FEISHU_MENU_EVENT_KEYS,
  buildFeishuSummaryMetrics,
  formatKeywordsInput,
  getOpenConsoleBase,
  isAutoDispatchDirty,
  isWatchlistDirty,
  needsConnectionAttention,
  parseKeywordsInput,
} from "../src/components/feishu/feishuHelpers.ts";

const executablePath = process.env.CHROME_BIN || [
  chromium.executablePath(), "/usr/bin/chromium", "/usr/bin/google-chrome",
].find(existsSync);

test("parseKeywordsInput and formatKeywordsInput normalize mixed separators", () => {
  assert.deepEqual(
    parseKeywordsInput(" Alert, OOM，报警\n 失败 , "),
    ["Alert", "OOM", "报警", "失败"]
  );
  assert.deepEqual(parseKeywordsInput("   "), []);
  assert.equal(formatKeywordsInput(["OOM", "P0"]), "OOM, P0");
  assert.equal(formatKeywordsInput(undefined), "");
});

test("getOpenConsoleBase switches between Feishu and Lark domains", () => {
  assert.equal(getOpenConsoleBase("feishu"), "https://open.feishu.cn");
  assert.equal(getOpenConsoleBase("lark"), "https://open.larksuite.com");
  assert.equal(getOpenConsoleBase(undefined), "https://open.feishu.cn");
});

test("buildFeishuSummaryMetrics reflects unconfigured and active states accurately", () => {
  const unconfigured = buildFeishuSummaryMetrics(null, [], null, DEFAULT_AUTODISPATCH_CONFIG);
  assert.deepEqual(
    unconfigured.map((m) => [m.id, m.tab, m.value, m.tone]),
    [
      ["bot", "connection", "待初始化", "warn"],
      ["oauth", "connection", "未连接", "neutral"],
      ["workspace", "workspace", "0 个群", "neutral"],
      ["watchlist", "watchlist", "0 / 20 群", "ok"],
    ]
  );

  const active = buildFeishuSummaryMetrics(
    {
      app_id: "cli_abc",
      bot_name: "Axon Bot",
      bot_avatar: "",
      bot_open_id: "ou_bot",
      bot_ready: true,
      bot_enabled: true,
      bot_running: true,
      user_ready: true,
      user_name: "Alice",
      user_open_id: "ou_user",
      user_ingestor_enabled: true,
      poller_running: true,
      include_feed_shortcuts: true,
      watchlist_chat_ids: ["oc_1", "oc_2"],
      max_total_chats: 20,
      poll_interval_sec: 90,
    },
    [
      { chat_id: "oc_main", name: "总工作台", chat_mode: "topic", created_at: "2026-12-20T00:00:00Z" },
      { chat_id: "oc_proj", name: "Axon", project_id: "p1", chat_mode: "topic", created_at: "2026-12-20T00:00:00Z" },
    ],
    {
      config: DEFAULT_AUTODISPATCH_CONFIG,
      dispatched_this_hour: 3,
      poller_running: true,
      recent: [],
    },
    { ...DEFAULT_AUTODISPATCH_CONFIG, max_per_hour: 24 }
  );

  assert.deepEqual(
    active.map((m) => [m.id, m.value, m.tone]),
    [
      ["bot", "运行中", "ok"],
      ["oauth", "已授权", "ok"],
      ["workspace", "2 个群", "ok"],
      ["watchlist", "2 / 20 群", "ok"],
    ]
  );
  assert.match(active[2].detail, /含总工作台/);
  assert.match(active[2].detail, /1 个项目群/);
  assert.match(active[3].detail, /旁听运行中/);
  assert.match(active[3].detail, /3\/24/);
});

test("isWatchlistDirty detects selection and toggle changes independent of order", () => {
  const status = {
    app_id: "cli_1",
    bot_name: "Bot",
    bot_avatar: "",
    bot_open_id: "ou_1",
    bot_ready: true,
    bot_enabled: true,
    user_ready: true,
    user_name: "Alice",
    user_open_id: "ou_2",
    user_ingestor_enabled: true,
    include_feed_shortcuts: true,
    watchlist_chat_ids: ["oc_1", "oc_2"],
    max_total_chats: 20,
    poll_interval_sec: 90,
  };

  assert.equal(isWatchlistDirty(status, ["oc_2", "oc_1"], true, true), false);
  assert.equal(isWatchlistDirty(status, ["oc_1"], true, true), true);
  assert.equal(isWatchlistDirty(status, ["oc_1", "oc_2"], false, true), true);
  assert.equal(isWatchlistDirty(status, ["oc_1", "oc_2"], true, false), true);
  assert.equal(isWatchlistDirty(null, ["oc_1"], true, true), false);
});

test("isAutoDispatchDirty detects config and keyword list edits", () => {
  const saved = {
    ...DEFAULT_AUTODISPATCH_CONFIG,
    auto_alert_keywords: ["OOM", "报警"],
  };
  assert.equal(isAutoDispatchDirty(saved, { ...saved }, "OOM, 报警"), false);
  assert.equal(isAutoDispatchDirty(saved, { ...saved }, "OOM，报警"), false);
  assert.equal(isAutoDispatchDirty(saved, { ...saved, auto_alert_enabled: true }, "OOM, 报警"), true);
  assert.equal(isAutoDispatchDirty(saved, { ...saved }, "OOM, 报警, 失败"), true);
  assert.equal(isAutoDispatchDirty(undefined, { ...saved }, "OOM"), false);
});

test("needsConnectionAttention flags missing bot readiness or search:message scope", () => {
  assert.equal(needsConnectionAttention(null, null), true);
  const readyStatus = {
    app_id: "cli_1",
    bot_name: "Bot",
    bot_avatar: "",
    bot_open_id: "ou_1",
    bot_ready: true,
    bot_enabled: true,
    user_ready: true,
    user_name: "Alice",
    user_open_id: "ou_2",
    user_ingestor_enabled: false,
    include_feed_shortcuts: true,
    watchlist_chat_ids: [],
    max_total_chats: 20,
    poll_interval_sec: 90,
  };
  assert.equal(needsConnectionAttention(readyStatus, null), false);
  assert.equal(
    needsConnectionAttention(readyStatus, {
      config: DEFAULT_AUTODISPATCH_CONFIG,
      dispatched_this_hour: 0,
      poller_running: false,
      global_search_status: "missing_scope",
      recent: [],
    }),
    true
  );
});

test("FeishuPanel keeps all API endpoints and exposes 3 cohesive tabs", () => {
  const panelSource = readFileSync(new URL("../src/components/FeishuPanel.tsx", import.meta.url), "utf8");
  const expectedEndpoints = [
    "/api/v1/feishu/status",
    "/api/v1/feishu/chats?q=",
    "/api/v1/feishu/register/start",
    "/api/v1/feishu/register/status?id=",
    "/api/v1/feishu/register/cancel",
    "/api/v1/feishu/config",
    "/api/v1/feishu/test",
    "/api/v1/feishu/oauth/start",
    "/api/v1/feishu/oauth/logout",
    "/api/v1/feishu/workspaces",
    "/api/v1/feishu/watchlist",
    "/api/v1/feishu/autodispatch",
  ];
  for (const ep of expectedEndpoints) {
    assert.ok(panelSource.includes(ep), `expected endpoint ${ep} in FeishuPanel.tsx`);
  }
  assert.match(panelSource, /机器人与授权/);
  assert.match(panelSource, /工作台与卡片/);
  assert.match(panelSource, /旁听与自动派活/);
  assert.equal(FEISHU_MENU_EVENT_KEYS.length, 5);
  assert.equal(FEISHU_COMMAND_EXAMPLES.length, 4);
});

test("FeishuPanel browser flow: summary navigation, tabs, dirty saves, and responsive layout", {
  skip: !executablePath && "Set CHROME_BIN to run the FeishuPanel browser test",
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
    viewport: { width: 1280, height: 820 },
    serviceWorkers: "block",
  });
  page.setDefaultTimeout(10000);

  const pageErrors = [];
  page.on("pageerror", (err) => pageErrors.push(err.message));

  let feishuStatus = {
    app_id: "cli_test_bot",
    has_app_secret: true,
    brand: "feishu",
    bot_name: "Axon 小助手",
    bot_avatar: "",
    bot_open_id: "ou_bot_1",
    owner_open_id: "ou_owner_1",
    bot_ready: true,
    bot_enabled: true,
    bot_running: true,
    user_ready: true,
    user_name: "测试用户",
    user_open_id: "ou_user_1",
    user_ingestor_enabled: true,
    poller_running: true,
    include_feed_shortcuts: true,
    watchlist_chat_ids: ["oc_alert_1"],
    max_total_chats: 20,
    poll_interval_sec: 90,
    public_group_trace_mode: "conclusion_only",
    public_url: "https://axon.example.com:7788",
    effective_public_url: "https://axon.example.com:7788",
  };
  let adStatus = {
    config: {
      ...DEFAULT_AUTODISPATCH_CONFIG,
      auto_alert_enabled: true,
      auto_alert_keywords: ["OOM"],
    },
    dispatched_this_hour: 2,
    poller_running: true,
    global_search_status: "ready",
    global_search_hint: "全局搜索权限已就绪",
    recent: [
      {
        id: "rec_1",
        kind: "self_command",
        chat_id: "oc_alert_1",
        chat_name: "线上值班群",
        message_id: "om_1",
        trigger: "/axon",
        target: "super",
        session_id: "sess_demo_1",
        snippet: "帮我看下这个报错",
        created_at: "2026-12-20T10:00:00Z",
      },
    ],
  };

  await page.route("**/api/v1/**", (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;

    if (path === "/api/v1/feishu/status") {
      return route.fulfill({ json: feishuStatus });
    }
    if (path === "/api/v1/feishu/config" && request.method() === "POST") {
      const body = request.postDataJSON();
      feishuStatus = {
        ...feishuStatus,
        ...body,
        effective_public_url: body.public_url ?? feishuStatus.effective_public_url,
      };
      return route.fulfill({ json: feishuStatus });
    }
    if (path === "/api/v1/feishu/watchlist" && request.method() === "POST") {
      const body = request.postDataJSON();
      feishuStatus = {
        ...feishuStatus,
        watchlist_chat_ids: body.chat_ids,
        user_ingestor_enabled: body.user_ingestor_enabled,
        include_feed_shortcuts: body.include_feed_shortcuts,
      };
      return route.fulfill({ json: feishuStatus });
    }
    if (path === "/api/v1/feishu/autodispatch") {
      if (request.method() === "PUT") {
        adStatus = { ...adStatus, config: request.postDataJSON() };
      }
      return route.fulfill({ json: adStatus });
    }
    if (path === "/api/v1/feishu/workspaces") {
      return route.fulfill({
        json: {
          workspaces: [
            {
              chat_id: "oc_ws_main",
              name: "Axon · 并发工作台",
              chat_mode: "topic",
              created_at: "2026-12-20T09:00:00Z",
            },
          ],
        },
      });
    }
    if (path === "/api/v1/feishu/chats") {
      return route.fulfill({
        json: {
          identity: "user",
          chats: [
            { chat_id: "oc_alert_1", name: "线上值班群", chat_type: "group", watched: true },
            { chat_id: "oc_dev_2", name: "研发讨论群", chat_type: "group", watched: false },
          ],
        },
      });
    }

    const staticData = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
      "/api/v1/sessions": { sessions: [] },
      "/api/v1/workers": { workers: [{ name: "codex" }, { name: "pi" }] },
      "/api/v1/projects": { projects: [{ id: "p_axon", name: "Axon" }] },
      "/api/v1/agents": { presets: [] },
      "/api/v1/routing/policy": { guardrail_mode: "warn", engines: {}, quick_rules: [] },
    };
    return route.fulfill({ json: staticData[path] ?? {} });
  });

  await page.goto(`${server.resolvedUrls.local[0]}settings`);
  await page.getByRole("button", { name: "飞书集成" }).click();

  // Top overview + 4 summary tiles
  await page.getByRole("heading", { name: "飞书机器人与旁听配置" }).waitFor();
  assert.equal(await page.locator(".feishu-summary-tile").count(), 4);
  await page.getByText("Axon 小助手").first().waitFor();

  // Tab 1 (default): connection & OAuth
  await page.getByText("应用凭据与长连接").waitFor();
  await page.getByText("个人 OAuth 2.0 授权").waitFor();

  // Click summary tile -> Tab 2: workspace & cards
  await page.locator(".feishu-summary-tile", { hasText: "话题工作台" }).click();
  await page.getByText("Axon · 并发工作台").waitFor();
  await page.getByRole("button", { name: /仅展示脱敏阶段/ }).click();
  await page.getByText(/仅展示脱敏阶段/).first().waitFor();

  // Collapsible bottom menu starts closed and opens cleanly
  const details = page.locator("details.feishu-collapsible");
  assert.equal(await details.getAttribute("open"), null);
  await details.locator("summary").click();
  await page.getByText("axon_workspace").waitFor();

  // Tab 3: watchlist & auto-dispatch
  await page.getByRole("tab", { name: /旁听与自动派活/ }).click();
  await page.getByText("研发讨论群").click();
  const saveWatchlistBtn = page.getByRole("button", { name: /保存白名单 · 有修改/ });
  await saveWatchlistBtn.waitFor();
  await saveWatchlistBtn.click();
  await page.getByText("白名单配置已保存并热更新生效").waitFor();

  // Recent auto-dispatch log rendered
  await page.getByText("帮我看下这个报错").waitFor();

  // Check zero horizontal overflow on desktop and mobile viewports
  const desktopOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > document.documentElement.clientWidth
  );
  assert.equal(desktopOverflow, false, "desktop layout should not overflow horizontally");

  await page.setViewportSize({ width: 390, height: 844 });
  const mobileOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > document.documentElement.clientWidth
  );
  assert.equal(mobileOverflow, false, "mobile layout should not overflow horizontally");
  assert.deepEqual(pageErrors, []);
});
