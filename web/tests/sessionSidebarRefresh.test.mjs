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

test("session sidebar refresh button reloads sessions and reports status", {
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

  let sessions = [
    {
      id: "sess-1",
      title: "初始会话",
      category: "coding",
      status: "idle",
      active_worker: { adapter_name: "codex" },
    },
  ];
  let failSessionsFetch = false;

  await page.route("**/api/v1/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/api/v1/sessions") {
      if (failSessionsFetch) {
        return route.fulfill({ status: 500, json: { error: "boom" } });
      }
      return route.fulfill({ json: { sessions } });
    }
    const data = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
      "/api/v1/sessions/sess-1/events": { events: [] },
      "/api/v1/sessions/sess-1/usage": { total: { total_tokens: 0 } },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });

  await page.goto(server.resolvedUrls.local[0]);
  await page.locator("aside .ax-session-item", { hasText: "初始会话" }).waitFor();

  const refreshBtn = page.locator("aside").getByRole("button", { name: "刷新会话列表" });
  await refreshBtn.waitFor();

  // Simulate a new session appearing on the server, then click refresh.
  sessions = [
    ...sessions,
    {
      id: "sess-2",
      title: "远端新增会话",
      category: "coding",
      status: "idle",
      active_worker: { adapter_name: "pi" },
    },
  ];
  await refreshBtn.click();

  await page.locator("aside .ax-session-item", { hasText: "远端新增会话" }).waitFor();
  await page.locator(".stage-float-toast").getByText("已刷新会话列表").waitFor();
  assert.equal(await refreshBtn.isDisabled(), false);

  // Simulate a failed refresh and verify error feedback & button recovery.
  failSessionsFetch = true;
  await refreshBtn.click();
  await page.locator(".stage-float-toast").getByText("刷新会话列表失败，请稍后重试").waitFor();
  assert.equal(await refreshBtn.isDisabled(), false);
});
