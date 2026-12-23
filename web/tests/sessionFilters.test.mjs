import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { filterSessions, getSessionCategoryMeta } from "../src/features/workspace/sessionFilters.ts";

const sessions = [
  { id: "new", category: "coding", tags: ["SDK", "UI"] },
  { id: "debug", category: "debug", pinned: true, tags: ["UI"] },
  { id: "old", category: "coding", tags: ["SDK2"] },
  { id: "pin", category: "coding", pinned: true, tags: ["UI"] },
  { id: "archived", status: "archived", pinned: true, tags: ["UI"] },
  { id: "noise", category: "noise", tags: ["SDK"] },
  { id: "hidden", category: "delegation" },
];
const ids = (result) => result.filteredSessions.map((s) => s.id);

test("pins keep recency within each group and obey archive and exact tag filters", () => {
  assert.deepEqual(ids(filterSessions(sessions, "all", "", true, "")), ["debug", "pin", "new", "old"]);
  assert.deepEqual(ids(filterSessions(sessions, "all", "SDK", true, "")), ["new"]);
  assert.deepEqual(ids(filterSessions(sessions, "archived", "UI", true, "")), ["archived"]);
});

test("secondary tags match and counts reflect the other filters", () => {
  const result = filterSessions(sessions, "coding", "UI", true, "");
  assert.deepEqual(ids(result), ["pin", "new"]);
  assert.equal(result.categoryCounts.all, 3);
  assert.equal(result.categoryCounts.debug, 1);
  assert.equal(result.categoryCounts.archived, 1);
  assert.deepEqual(result.tagOptions.map((t) => [t.value, t.badge]), [["UI", 2], ["SDK", 1], ["SDK2", 1]]);
});

test("automatic cleanup excludes pinned, running and out-of-scope conversations", () => {
  const result = filterSessions([
    ...sessions,
    { id: "safe", category: "noise", pinned: true, tags: ["UI"] },
    { id: "busy", category: "noise", status: "running", tags: ["UI"] },
    { id: "match", category: "noise", tags: ["UI"] },
  ], "all", "UI", true, "");
  assert.deepEqual(ids(result), ["debug", "pin", "safe", "new"]);
  assert.deepEqual(result.noiseSessionIds, ["match"]);
});

test("dynamic AI categories populate categoryTabs sorted by count and filter cleanly", () => {
  const dynamicSessions = [
    { id: "a1", category: "数据工程", tags: ["Spark"] },
    { id: "a2", category: "数据工程", tags: ["Airflow"] },
    { id: "a3", category: "代码评审", tags: ["代码评审"] },
    { id: "a4", category: "delegation" },
    { id: "a5", category: "noise" },
    { id: "a6", status: "archived", category: "数据工程" },
  ];
  const allRes = filterSessions(dynamicSessions, "all", "", true, "");
  assert.deepEqual(
    allRes.categoryTabs.map((t) => [t.key, t.label, t.count]),
    [
      ["all", "全部", 3],
      ["数据工程", "数据工程", 2],
      ["代码评审", "代码评审", 1],
      ["delegation", "委派", 1],
      ["noise", "无效", 1],
      ["archived", "归档", 1],
    ]
  );
  assert.deepEqual(allRes.availableCategories, ["数据工程", "代码评审", "delegation", "noise"]);
  const dataRes = filterSessions(dynamicSessions, "数据工程", "", true, "");
  assert.deepEqual(ids(dataRes), ["a1", "a2"]);
  assert.equal(getSessionCategoryMeta("数据工程")?.className, "cat-ops");
  assert.equal(getSessionCategoryMeta("故障排查")?.className, "cat-debug");

  // Anchoring to workspace taxonomy keeps tabs & pickers stable even on 0-hit search results.
  const emptySearch = filterSessions([], "数据工程", "", true, "", ["数据工程", "代码评审"]);
  assert.deepEqual(
    emptySearch.categoryTabs.map((t) => [t.key, t.count]),
    [["all", 0], ["数据工程", 0], ["代码评审", 0], ["delegation", 0], ["noise", 0], ["archived", 0]]
  );
  assert.deepEqual(emptySearch.availableCategories, ["数据工程", "代码评审", "delegation", "noise"]);
});

test("category strip wraps cleanly without scrolling or fading override", () => {
  const css = ["v1", "overhaul"].map((file) =>
    readFileSync(new URL(`../src/design/${file}.css`, import.meta.url), "utf8")
  ).join("\n");
  const rules = css.match(/\.ax-cat-strip\s*\{[^}]+\}/g).join("\n");
  assert.match(rules, /flex-wrap:\s*wrap/);
  assert.doesNotMatch(rules, /mask-image|overflow-x/);
});
