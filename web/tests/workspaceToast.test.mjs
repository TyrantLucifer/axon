import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import test from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

const executablePath = process.env.CHROME_BIN || [
  chromium.executablePath(), "/usr/bin/chromium", "/usr/bin/google-chrome",
].find(existsSync);

test("pin and unpin feedback never displaces the conversation", {
  skip: !executablePath && "Set CHROME_BIN to run the workspace browser test",
}, async (t) => {
  // Load the whole app, without the dev proxy to a live axond.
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
  const session = {
    id: "demo", title: "置顶测试", category: "coding", status: "idle",
    active_worker: { adapter_name: "codex" }, pinned: false,
  };
  await page.route("**/api/v1/**", (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path === "/api/v1/sessions/demo" && request.method() === "PATCH") {
      Object.assign(session, request.postDataJSON());
      return route.fulfill({ json: session });
    }
    const data = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
      "/api/v1/sessions": { sessions: [session] },
      "/api/v1/sessions/demo/events": { events: [] },
      "/api/v1/sessions/demo/usage": { total: { total_tokens: 0 } },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });
  await page.goto(server.resolvedUrls.local[0]);
  const row = page.locator("aside .ax-session-item").first();
  const messages = page.locator(".messages-scroll");
  const toast = page.locator(".stage-float-toast");
  await row.waitFor();
  await page.evaluate(() => document.fonts.ready);
  const before = await messages.boundingBox();
  assert.ok(before?.width > 0);
  for (const [action, feedback] of [["置顶对话", "对话已置顶"], ["取消置顶", "已取消置顶"]]) {
    await row.hover();
    await row.getByTitle(action).click();
    await toast.getByText(feedback).waitFor();
    assert.deepEqual(await messages.boundingBox(), before);
    const box = await toast.boundingBox();
    assert.ok(box.height < 50, "single-line toast must not stretch vertically");
    assert.ok(Math.abs(box.x + box.width / 2 - before.x - before.width / 2) < 1);
  }
  await toast.waitFor({ state: "hidden" });
  assert.deepEqual(await messages.boundingBox(), before);
});
