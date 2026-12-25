import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  buildSessionHierarchy,
  filterSessions,
  getAncestorChain,
  getSessionCategoryMeta,
} from "../src/features/workspace/sessionFilters.ts";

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

test("buildSessionHierarchy separates parent and child sessions and collapses children by default", () => {
  const treeSessions = [
    { id: "p1", title: "主会话 1", category: "coding", status: "idle" },
    { id: "c1", parent_session_id: "p1", title: "子会话 1", category: "delegation", status: "running" },
    { id: "gc1", parent_session_id: "c1", title: "孙会话 1", category: "delegation", status: "idle" },
    { id: "c2", parent_session_id: "p1", title: "代码评审子会话", category: "代码评审", status: "idle" },
    { id: "sc1", parent_session_id: "super_1", title: "中枢子任务", category: "delegation", status: "running" },
    { id: "p2", title: "主会话 2", category: "coding", status: "idle" },
    { id: "ext_del", title: "历史外部委派", category: "delegation", status: "idle" },
    { id: "orphan", parent_session_id: "deleted_parent", title: "孤儿子会话", category: "delegation", status: "idle" },
  ];
  const byId = new Map([
    ["super_1", { id: "super_1", is_super: true, title: "中枢主脑 · Axon Core", status: "idle" }],
    ...treeSessions.map((s) => [s.id, s]),
  ]);

  // Default collapsed: only top-level parents appear in rows (+ collapsed orphan section);
  // attached children are NOT counted as noise-hidden.
  const collapsed = buildSessionHierarchy({
    sessions: treeSessions,
    allSessionsById: byId,
    category: "all",
    tag: "",
    hideNoise: true,
    selectedId: "p1",
    superSessionId: "super_1",
  });
  assert.deepEqual(
    collapsed.rows.map((r) => (r.kind === "section" ? `sec:${r.sectionId}:${r.count}` : `${r.session.id}(d=${r.depth},ch=${r.childCount},run=${r.runningChildCount})`)),
    ["p1(d=0,ch=3,run=1)", "p2(d=0,ch=0,run=0)", "sec:detached_children:1"]
  );
  assert.equal(collapsed.superChildSummary.totalCount, 1);
  assert.equal(collapsed.superChildSummary.runningCount, 1);
  assert.equal(collapsed.categoryCounts.all, 2);
  assert.equal(collapsed.hiddenByHygieneCount, 1); // only unattached ext_del

  // Expanding p1 + c1 + super reveals multi-level indented tree and section dividers.
  const expanded = buildSessionHierarchy({
    sessions: treeSessions,
    allSessionsById: byId,
    category: "all",
    tag: "",
    hideNoise: true,
    selectedId: "gc1",
    superSessionId: "super_1",
    expandedParentIds: new Set(["p1", "c1"]),
    superExpanded: true,
    detachedExpanded: true,
  });
  assert.deepEqual(
    expanded.rows.map((r) => (r.kind === "section" ? `sec:${r.sectionId}` : `${r.session.id}@d${r.depth}`)),
    [
      "sec:super_children",
      "sc1@d1",
      "sec:parents",
      "p1@d0",
      "c1@d1",
      "gc1@d2",
      "c2@d1",
      "p2@d0",
      "sec:detached_children",
      "orphan@d1",
    ]
  );

  // Ancestor chain traces grandchild -> child -> parent safely.
  assert.deepEqual(getAncestorChain("gc1", byId), ["c1", "p1"]);

  // Substantive category tab keeps parent's children expandable and promotes cross-category child with parentTitle.
  const reviewTab = buildSessionHierarchy({
    sessions: treeSessions,
    allSessionsById: byId,
    category: "代码评审",
    tag: "",
    hideNoise: true,
    selectedId: "",
    superSessionId: "super_1",
  });
  assert.equal(reviewTab.rows.length, 1);
  assert.equal(reviewTab.rows[0].kind, "session");
  assert.equal(reviewTab.rows[0].session.id, "c2");
  assert.equal(reviewTab.rows[0].parentTitle, "主会话 1");

  // Delegation tab shows flat rows with parent breadcrumb hints.
  const delTab = buildSessionHierarchy({
    sessions: treeSessions,
    allSessionsById: byId,
    category: "delegation",
    tag: "",
    hideNoise: true,
    selectedId: "",
    superSessionId: "super_1",
  });
  const scRow = delTab.rows.find((r) => r.kind === "session" && r.session.id === "sc1");
  assert.equal(scRow?.parentTitle, "中枢主脑 · Axon Core");
});

test("buildSessionHierarchy handles cycles, pinned children, and auto-expanded search cleanly", () => {
  const cyclicAndPinned = [
    { id: "p1", title: "父会话", category: "coding", status: "idle" },
    { id: "c_pin", parent_session_id: "p1", title: "置顶子会话", category: "delegation", pinned: true, status: "idle" },
    { id: "cyc_a", parent_session_id: "cyc_b", title: "环 A", category: "coding", status: "idle" },
    { id: "cyc_b", parent_session_id: "cyc_a", title: "环 B", category: "coding", status: "idle" },
  ];
  const byId = new Map(cyclicAndPinned.map((s) => [s.id, s]));

  const res = buildSessionHierarchy({
    sessions: cyclicAndPinned,
    allSessionsById: byId,
    category: "all",
    tag: "",
    hideNoise: true,
    selectedId: "",
  });
  // Pinned child is promoted to top with parentTitle; cyclic nodes neither hang nor vanish.
  assert.deepEqual(
    res.rows.map((r) => (r.kind === "session" ? r.session.id : r.key)),
    ["c_pin", "p1", "cyc_a", "cyc_b"]
  );
  assert.equal(res.rows[0].kind === "session" && res.rows[0].parentTitle, "父会话");
  assert.deepEqual(getAncestorChain("cyc_a", byId), ["cyc_b"]);
});
