import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import test from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

const executablePath = process.env.CHROME_BIN || [
  chromium.executablePath(), "/usr/bin/chromium", "/usr/bin/google-chrome",
].find(existsSync);

test("long session snaps to bottom on open and mobile time capsule jumps across unloaded history", {
  skip: !executablePath && "Set CHROME_BIN to run the mobile capsule browser test",
}, async (t) => {
  const server = await createServer({
    configFile: false,
    server: { host: "127.0.0.1", port: 0, hmr: false },
  });
  t.after(() => server.close());
  await server.listen();

  const browser = await chromium.launch({ executablePath });
  t.after(() => browser.close());

  // Mobile viewport (iPhone 14 width) where desktop TurnRail is hidden
  const page = await browser.newPage({
    viewport: { width: 390, height: 844 },
    serviceWorkers: "block",
  });
  page.setDefaultTimeout(10000);

  const session = {
    id: "sess_giant",
    title: "巨长移动端会话",
    category: "coding",
    status: "idle",
    active_worker: { adapter_name: "codex" },
  };

  // Build 40 turns (80 compacted events)
  const allEvents = [];
  const turnIndex = [];
  const baseMs = Date.parse("2026-12-20T09:00:00Z");
  let seq = 0;
  for (let i = 1; i <= 40; i++) {
    seq += 1;
    const ts = new Date(baseMs + i * 60_000).toISOString();
    allEvents.push({
      seq,
      session_id: session.id,
      type: "user.message",
      source_surface: "web",
      timestamp: ts,
      payload: { text: `第 ${i} 轮提问：检查巨长会话性能与跳转表现` },
    });
    turnIndex.push({
      seq,
      index: i,
      preview: `第 ${i} 轮提问：检查巨长会话性能与跳转表现`,
      timestamp: ts,
    });
    seq += 1;
    allEvents.push({
      seq,
      session_id: session.id,
      type: "worker.delta",
      worker: "codex",
      timestamp: new Date(baseMs + i * 60_000 + 5_000).toISOString(),
      payload: {
        delta: `第 ${i} 轮回复详情。\n\n` + "这是一段用于撑开垂直高度的长正文内容。".repeat(6),
      },
    });
  }

  let sawTailRequest = false;
  let sawAroundRequest = false;

  await page.route("**/api/v1/**", (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname;
    if (path === `/api/v1/sessions/${session.id}/events`) {
      const afterSeq = Number(url.searchParams.get("after_seq") || "0");
      const tail = Number(url.searchParams.get("tail") || "0");
      const aroundSeq = Number(url.searchParams.get("around_seq") || "0");
      const includeTurnIndex = url.searchParams.get("include_turn_index") === "1";

      if (afterSeq > 0) {
        return route.fulfill({
          json: { events: [], latest_seq: 80, runtime: { running: false, queue: [] } },
        });
      }
      if (aroundSeq > 0) {
        sawAroundRequest = true;
        const idx = allEvents.findIndex((e) => e.seq >= aroundSeq);
        const start = Math.max(0, idx - 2);
        const slice = allEvents.slice(start, start + 14);
        return route.fulfill({
          json: {
            events: slice,
            latest_seq: 80,
            oldest_seq: slice[0].seq,
            has_more_before: start > 0,
            has_more_after: start + 14 < allEvents.length,
            runtime: { running: false, queue: [] },
          },
        });
      }
      if (tail > 0) {
        sawTailRequest = true;
        // Return only last 10 turns (20 events) so earlier turns are unloaded
        const slice = allEvents.slice(allEvents.length - 20);
        return route.fulfill({
          json: {
            events: slice,
            latest_seq: 80,
            oldest_seq: slice[0].seq,
            has_more_before: true,
            has_more_after: false,
            ...(includeTurnIndex ? { turn_index: turnIndex } : {}),
            runtime: { running: false, queue: [] },
          },
        });
      }
    }

    const data = {
      "/api/v1/auth/me": { authenticated: true, auth_mode: "none" },
      "/api/v1/sessions": { sessions: [session] },
      "/api/v1/sessions/sess_giant/usage": { total: { total_tokens: 0 } },
    };
    return route.fulfill({ json: data[path] ?? {} });
  });

  await page.goto(server.resolvedUrls.local[0]);

  // Wait for tail turn #40 to render and verify viewport snapped to bottom
  await page.getByText("第 40 轮提问：检查巨长会话性能与跳转表现").waitFor();
  assert.equal(sawTailRequest, true, "initial load must use tail pagination");

  const distFromBottom = await page.evaluate(() => {
    const el = document.querySelector(".messages-scroll");
    if (!el) return -1;
    return el.scrollHeight - el.scrollTop - el.clientHeight;
  });
  assert.ok(distFromBottom >= 0 && distFromBottom < 40, `expected initial open to snap to bottom, got distFromBottom=${distFromBottom}`);

  // Mobile floating time capsule pill should be visible with 40 total turns
  const capsuleBtn = page.locator(".mobile-capsule-trigger");
  await capsuleBtn.waitFor({ state: "visible" });
  const capsuleText = (await capsuleBtn.innerText()).trim();
  assert.match(capsuleText, /\/40$/);

  // Open Mobile Time Capsule Sheet and jump directly to unloaded Turn #1
  await capsuleBtn.click();
  await page.getByText("时间胶囊 · 轮次目录").waitFor({ state: "visible" });
  await page.getByRole("button", { name: "回到开头" }).click();

  await page.getByText("第 1 轮提问：检查巨长会话性能与跳转表现").waitFor();
  assert.equal(sawAroundRequest, true, "jumping to unloaded turn must fetch around_seq");

  // Back-to-latest pill should appear and snap back to Turn #40
  const backLatestBtn = page.locator(".jump-bottom-pill");
  await backLatestBtn.waitFor({ state: "visible" });
  await backLatestBtn.click();
  await page.getByText("第 40 轮提问：检查巨长会话性能与跳转表现").waitFor();
});
